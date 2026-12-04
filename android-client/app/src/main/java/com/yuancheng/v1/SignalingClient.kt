package com.yuancheng.v1

import android.content.Context
import android.net.ConnectivityManager
import android.net.Network
import android.net.NetworkCapabilities
import android.net.NetworkRequest
import android.os.Build
import okhttp3.*
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody.Companion.toRequestBody
import org.json.JSONObject
import java.net.Inet4Address
import java.net.Inet6Address
import java.net.NetworkInterface
import java.security.SecureRandom
import java.util.concurrent.Executors
import java.util.concurrent.ScheduledFuture
import java.util.concurrent.TimeUnit

class SignalingClient(
    private val context: Context,
    private val onState: (ConnectionState, FailureCode?, String) -> Unit,
    private val onDevices: (List<DeviceInfo>) -> Unit,
    private val onOffer: (sessionId: String, fromId: String, sdp: String) -> Unit,
    private val onAnswer: (sessionId: String, fromId: String, sdp: String) -> Unit,
    private val onIceCandidate: (sessionId: String, fromId: String, candidateJson: String) -> Unit,
    private val onDisconnectPeer: () -> Unit,
    private val onConnectError: (FailureCode, String) -> Unit
) {
    private val prefs = context.getSharedPreferences("yuancheng_v1", Context.MODE_PRIVATE)
    private val http = OkHttpClient.Builder()
        .connectTimeout(10, TimeUnit.SECONDS)
        .readTimeout(0, TimeUnit.MILLISECONDS)
        .build()
    private val scheduler = Executors.newSingleThreadScheduledExecutor()

    private var ws: WebSocket? = null
    private var hbFuture: ScheduledFuture<*>? = null
    private var savedUsername: String = ""
    private var savedPassword: String = ""
    @Volatile private var closedByUser = false
    @Volatile private var connecting = false
    private var netCallbackRegistered = false
    @Volatile private var lastNetworkHandle: Long = -1L

    @Volatile var stunUrl: String = ""
        private set
    @Volatile var serverUrl: String = ""
        private set

    val deviceId: String by lazy {
        prefs.getString("device_id", null) ?: ("and-" + randomHex(8)).also {
            prefs.edit().putString("device_id", it).apply()
        }
    }

    private val deviceSecret: String by lazy {
        prefs.getString("device_secret", null) ?: randomHex(24).also {
            prefs.edit().putString("device_secret", it).apply()
        }
    }

    private fun randomHex(bytes: Int): String {
        val buf = ByteArray(bytes)
        SecureRandom().nextBytes(buf)
        return buf.joinToString("") { "%02x".format(it) }
    }

    fun connect(server: String, username: String, password: String, isRegister: Boolean = false) {
        serverUrl = server.trimEnd('/')
        savedUsername = username.trim()
        savedPassword = password
        closedByUser = false
        registerNetworkCallback()
        doConnect(isRegister)
    }

    fun logout() {
        closedByUser = true
        hbFuture?.cancel(false)
        ws?.close(1000, "logout")
        ws = null
        connecting = false
    }

    private fun registerNetworkCallback() {
        if (netCallbackRegistered) return
        val cm = context.getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager ?: return
        netCallbackRegistered = true
        val req = NetworkRequest.Builder()
            .addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
            .build()
        cm.registerNetworkCallback(req, object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(network: Network) {
                val handle = network.networkHandle
                if (lastNetworkHandle == -1L) {
                    lastNetworkHandle = handle
                    return
                }
                if (handle != lastNetworkHandle) {
                    lastNetworkHandle = handle
                    if (!closedByUser && savedUsername.isNotEmpty()) {
                        scheduler.schedule({ reconnectNow() }, 500, TimeUnit.MILLISECONDS)
                    }
                }
            }
        })
    }

    @Synchronized
    fun reconnectNow() {
        if (closedByUser || savedUsername.isEmpty() || connecting) return
        ws?.cancel()
        ws = null
        hbFuture?.cancel(false)
        doConnect()
    }

    private fun scheduleReconnect() {
        if (closedByUser || savedUsername.isEmpty()) return
        scheduler.schedule({ reconnectNow() }, 2500, TimeUnit.MILLISECONDS)
    }

    @Synchronized
    private fun doConnect(isRegister: Boolean = false) {
        if (connecting || closedByUser) return
        connecting = true
        onState(ConnectionState.AUTHENTICATING, null, if (isRegister) "正在注册账号" else "正在登录信令服务器")

        val body = JSONObject()
            .put("username", savedUsername)
            .put("password", savedPassword)
            .toString()
            .toRequestBody("application/json".toMediaType())

        val endpoint = if (isRegister) "/api/register" else "/api/login"
        val req = Request.Builder().url("$serverUrl$endpoint").post(body).build()
        http.newCall(req).enqueue(object : Callback {
            override fun onFailure(call: Call, e: java.io.IOException) {
                connecting = false
                onState(ConnectionState.DISCONNECTED, FailureCode.SIGNALING_FAILED, e.message ?: "无法连接服务器")
                scheduleReconnect()
            }

            override fun onResponse(call: Call, response: Response) {
                val raw = response.body?.string() ?: "{}"
                val json = try {
                    JSONObject(raw)
                } catch (_: Exception) {
                    JSONObject().put("error", if (response.code == 404) "服务器未开启注册接口(404)，请先更新服务端" else "服务器返回异常(${response.code})")
                }
                val token = json.optString("token")
                if (!response.isSuccessful || token.isEmpty()) {
                    connecting = false
                    onState(ConnectionState.FAILED, FailureCode.AUTH_FAILED, json.optString("error", "认证失败(${response.code})"))
                    return
                }
                stunUrl = json.optString("stunAddr")
                openWebSocket(token)
            }
        })
    }

    private fun openWebSocket(token: String) {
        onState(ConnectionState.SIGNALING, null, "正在建立 WebSocket 信令")
        val wsUrl = when {
            serverUrl.startsWith("https://") -> "wss://" + serverUrl.removePrefix("https://") + "/ws"
            else -> "ws://" + serverUrl.removePrefix("http://") + "/ws"
        }
        val req = Request.Builder().url(wsUrl).build()
        ws = http.newWebSocket(req, object : WebSocketListener() {
            override fun onOpen(webSocket: WebSocket, response: Response) {
                val (netType, v4, v6) = detectNetwork()
                val dev = JSONObject()
                    .put("deviceId", deviceId)
                    .put("deviceName", "${Build.MANUFACTURER} ${Build.MODEL}")
                    .put("deviceType", "android")
                    .put("os", "Android ${Build.VERSION.RELEASE}")
                    .put("networkType", netType)
                    .put("ipv4Available", v4)
                    .put("ipv6Available", v6)

                sendJson(JSONObject()
                    .put("type", "auth")
                    .put("token", token)
                    .put("deviceSecret", deviceSecret)
                    .put("device", dev))

                hbFuture?.cancel(false)
                hbFuture = scheduler.scheduleAtFixedRate({
                    val (nt, has4, has6) = detectNetwork()
                    val ok = ws?.send(JSONObject()
                        .put("type", "heartbeat")
                        .put("device", JSONObject()
                            .put("deviceId", deviceId)
                            .put("networkType", nt)
                            .put("ipv4Available", has4)
                            .put("ipv6Available", has6)).toString()) ?: false
                    if (!ok) {
                        reconnectNow()
                    }
                }, 10, 10, TimeUnit.SECONDS)
                connecting = false
            }

            override fun onMessage(webSocket: WebSocket, text: String) {
                val msg = try { JSONObject(text) } catch (_: Exception) { return }
                when (msg.optString("type")) {
                    "auth_ok" -> {
                        onState(ConnectionState.ONLINE, null, "已上线")
                        onDevices(DeviceInfo.listFromJson(msg.optJSONArray("devices")))
                    }
                    "auth_error" -> {
                        onState(ConnectionState.FAILED, FailureCode.AUTH_FAILED, msg.optString("error"))
                    }
                    "device_list" -> {
                        onDevices(DeviceInfo.listFromJson(msg.optJSONArray("devices")))
                    }
                    "connect_error" -> {
                        val code = FailureCode.values().firstOrNull { it.code == msg.optString("errorCode") }
                            ?: FailureCode.TARGET_OFFLINE
                        onConnectError(code, msg.optString("error"))
                    }
                    "sdp_offer" -> onOffer(msg.optString("sessionId"), msg.optString("fromDeviceId"), msg.optString("sdp"))
                    "sdp_answer" -> onAnswer(msg.optString("sessionId"), msg.optString("fromDeviceId"), msg.optString("sdp"))
                    "ice_candidate" -> onIceCandidate(msg.optString("sessionId"), msg.optString("fromDeviceId"), msg.optString("candidate"))
                    "disconnect_peer" -> onDisconnectPeer()
                }
            }

            override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                connecting = false
                if (webSocket === ws) {
                    ws = null
                    onState(ConnectionState.DISCONNECTED, FailureCode.SIGNALING_FAILED, t.message ?: "信令断开，正在重连...")
                    scheduleReconnect()
                }
            }

            override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                connecting = false
                if (webSocket === ws) {
                    ws = null
                    onState(ConnectionState.DISCONNECTED, null, "连接已关闭")
                    scheduleReconnect()
                }
            }
        })
    }

    fun sendJson(obj: JSONObject) {
        val ok = ws?.send(obj.toString()) ?: false
        if (!ok) {
            reconnectNow()
        }
    }

    fun close() {
        closedByUser = true
        hbFuture?.cancel(false)
        ws?.close(1000, "bye")
        scheduler.shutdownNow()
    }

    private fun detectNetwork(): Triple<String, Boolean, Boolean> {
        var netType = "unknown"
        val cm = context.getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager
        val caps = cm?.getNetworkCapabilities(cm.activeNetwork)
        if (caps != null) {
            netType = when {
                caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) -> "wifi"
                caps.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR) -> "cellular"
                caps.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET) -> "ethernet"
                else -> "other"
            }
        }
        var hasV4 = false
        var hasV6 = false
        try {
            val ifaces = NetworkInterface.getNetworkInterfaces()
            while (ifaces.hasMoreElements()) {
                val iface = ifaces.nextElement()
                if (!iface.isUp || iface.isLoopback) continue
                val addrs = iface.inetAddresses
                while (addrs.hasMoreElements()) {
                    val addr = addrs.nextElement()
                    if (addr is Inet4Address) hasV4 = true
                    if (addr is Inet6Address && !addr.isLinkLocalAddress) hasV6 = true
                }
            }
        } catch (_: Exception) {}
        return Triple(netType, hasV4, hasV6)
    }
}
