package com.yuancheng.v1

import org.json.JSONArray
import org.json.JSONObject

enum class ConnectionState {
    OFFLINE,
    ONLINE,
    AUTHENTICATING,
    SIGNALING,
    STUN_DISCOVERY,
    ICE_GATHERING,
    ICE_CHECKING,
    P2P_CONNECTED,
    STREAMING,
    DISCONNECTED,
    FAILED
}

enum class FailureCode(val code: String, val label: String, val suggestion: String) {
    TARGET_OFFLINE("A", "目标设备离线", "请确认被控电脑已开机并运行客户端。"),
    AUTH_FAILED("B", "账号或设备认证失败", "请检查账号密码及设备授权状态。"),
    SIGNALING_FAILED("C", "信令服务器连接失败", "请检查信令服务器地址与端口连通性。"),
    STUN_UNAVAILABLE("D", "STUN 服务器不可用", "请检查服务端 UDP 3478 端口是否放行。"),
    UDP_BLOCKED("E", "UDP 被网络或防火墙阻断", "当前网络可能禁用了 UDP 出入站。"),
    NAT_TRAVERSAL_FAILED("F", "NAT 穿透失败", "双端处于严格受限 NAT 后且系统禁用中继，请尝试切换网络。"),
    ROUTE_UNREACHABLE("G", "IPv4 / IPv6 路由不可达", "请检查双端网络路由连通性。"),
    ICE_CHECK_FAILED("H", "ICE 连通性检查失败", "所有候选地址对连通性探测均未成功。"),
    DTLS_FAILED("I", "DTLS 身份验证失败", "端到端 DTLS 握手校验未通过。"),
    MEDIA_NEG_FAILED("J", "媒体协商失败", "SDP 编解码协商失败。"),
    CAPTURE_PERMISSION("K", "屏幕采集权限不足", "请授予被控端屏幕采集权限。"),
    ENCODER_INIT_FAILED("L", "硬件编码器初始化失败", "请检查被控端显卡驱动或切换软件编码。")
}

data class DeviceInfo(
    val deviceId: String,
    val deviceName: String,
    val deviceType: String,
    val os: String,
    val authorized: Boolean,
    val online: Boolean,
    val lastSeenAt: String,
    val networkType: String,
    val ipv4Available: Boolean,
    val ipv6Available: Boolean,
    val publicIp: String = ""
) {
    companion object {
        fun fromJson(obj: JSONObject): DeviceInfo = DeviceInfo(
            deviceId = obj.optString("deviceId"),
            deviceName = obj.optString("deviceName"),
            deviceType = obj.optString("deviceType"),
            os = obj.optString("os"),
            authorized = obj.optBoolean("authorized", true),
            online = obj.optBoolean("online", false),
            lastSeenAt = obj.optString("lastSeenAt"),
            networkType = obj.optString("networkType", "unknown"),
            ipv4Available = obj.optBoolean("ipv4Available", false),
            ipv6Available = obj.optBoolean("ipv6Available", false),
            publicIp = obj.optString("publicIp", "")
        )

        fun listFromJson(arr: JSONArray?): List<DeviceInfo> {
            if (arr == null) return emptyList()
            val out = mutableListOf<DeviceInfo>()
            for (i in 0 until arr.length()) {
                out.add(fromJson(arr.getJSONObject(i)))
            }
            return out
        }
    }
}

data class StateEvent(
    val state: ConnectionState,
    val enteredAtMs: Long,
    var exitedAtMs: Long? = null,
    val errorCode: FailureCode? = null,
    val detail: String = ""
)
