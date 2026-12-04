package com.yuancheng.v1

import android.content.Context
import android.content.Intent
import android.media.projection.MediaProjection
import android.net.Uri
import android.os.Build
import android.os.Environment
import android.util.Log
import androidx.documentfile.provider.DocumentFile
import org.json.JSONArray
import org.json.JSONObject
import org.webrtc.*
import java.io.File
import java.io.FileOutputStream
import java.nio.ByteBuffer
import java.nio.ByteOrder
import java.nio.charset.StandardCharsets
import java.security.SecureRandom
import java.util.concurrent.Executors

data class RemoteEntry(val name: String, val path: String, val isDir: Boolean, val size: Long)

class WebRtcP2PClient(
    private val context: Context,
    private val eglBase: EglBase,
    private val signaling: SignalingClient,
    private val onState: (ConnectionState, FailureCode?, String) -> Unit,
    private val onVideoTrack: (VideoTrack) -> Unit,
    private val onStats: (fps: Double, rttMs: Double, path: String, rxKb: Long) -> Unit,
    private val onTransferProgress: (String) -> Unit = {},
    private val onRemoteDirList: (path: String, entries: List<RemoteEntry>) -> Unit = { _, _ -> }
) {
    private val factory: PeerConnectionFactory
    private val transferExecutor = Executors.newSingleThreadExecutor()
    private var pc: PeerConnection? = null
    private var dc: DataChannel? = null
    private var ftDc: DataChannel? = null
    private var currentSessionId: String = ""
    private var currentPeerId: String = ""
    private var remoteDescSet = false
    private val pendingCandidates = mutableListOf<IceCandidate>()
    private var mediaProjectionData: Intent? = null
    private var videoCapturer: VideoCapturer? = null
    private var surfaceTextureHelper: SurfaceTextureHelper? = null
    private var videoSource: VideoSource? = null
    private var localVideoTrack: VideoTrack? = null

    fun setMediaProjectionData(data: Intent?) {
        mediaProjectionData = data
    }

    fun hasMediaProjectionPermission(): Boolean = mediaProjectionData != null

    private data class IncomingFile(val relPath: String, val size: Long, val fos: FileOutputStream, var written: Long = 0L)
    private val incomingFiles = mutableMapOf<String, IncomingFile>()

    init {
        PeerConnectionFactory.initialize(
            PeerConnectionFactory.InitializationOptions.builder(context)
                .createInitializationOptions()
        )
        val decoderFactory = DefaultVideoDecoderFactory(eglBase.eglBaseContext)
        val encoderFactory = DefaultVideoEncoderFactory(eglBase.eglBaseContext, true, true)
        factory = PeerConnectionFactory.builder()
            .setVideoDecoderFactory(decoderFactory)
            .setVideoEncoderFactory(encoderFactory)
            .createPeerConnectionFactory()
    }

    private fun createPeerConnection(stun: String): PeerConnection? {
        // Strictly STUN only — Zero TURN / Zero Relay
        val iceServers = listOf(PeerConnection.IceServer.builder(stun).createIceServer())
        val rtcConfig = PeerConnection.RTCConfiguration(iceServers).apply {
            iceTransportsType = PeerConnection.IceTransportsType.ALL
            sdpSemantics = PeerConnection.SdpSemantics.UNIFIED_PLAN
        }

        return factory.createPeerConnection(rtcConfig, object : PeerConnection.Observer {
            override fun onSignalingChange(s: PeerConnection.SignalingState?) {}
            override fun onIceConnectionReceivingChange(b: Boolean) {}
            override fun onIceGatheringChange(s: PeerConnection.IceGatheringState?) {
                if (s == PeerConnection.IceGatheringState.GATHERING) {
                    onState(ConnectionState.ICE_GATHERING, null, "正在收集 Host 与 STUN 候选地址")
                }
            }
            override fun onIceCandidatesRemoved(arr: Array<out IceCandidate>?) {}
            override fun onAddStream(stream: MediaStream?) {}
            override fun onRemoveStream(stream: MediaStream?) {}
            override fun onRenegotiationNeeded() {}
            override fun onDataChannel(channel: DataChannel?) {
                if (channel?.label() == "file-transfer") {
                    bindFileChannel(channel)
                } else {
                    dc = channel
                    channel?.registerObserver(object : DataChannel.Observer {
                        override fun onBufferedAmountChange(previousAmount: Long) {}
                        override fun onStateChange() {}
                        override fun onMessage(buffer: DataChannel.Buffer) {
                            if (buffer.binary) return
                            val bytes = ByteArray(buffer.data.remaining())
                            buffer.data.get(bytes)
                            val raw = String(bytes, StandardCharsets.UTF_8)
                            RemoteAccessibilityService.instance?.handleInput(raw)
                        }
                    })
                }
            }

            override fun onIceCandidate(cand: IceCandidate) {
                Log.i("YuanChengP2P", "local ICE cand: ${cand.sdp}")
                val candJson = JSONObject()
                    .put("candidate", cand.sdp)
                    .put("sdpMid", cand.sdpMid)
                    .put("sdpMLineIndex", cand.sdpMLineIndex)
                    .toString()
                signaling.sendJson(
                    JSONObject()
                        .put("type", "ice_candidate")
                        .put("sessionId", currentSessionId)
                        .put("targetDeviceId", currentPeerId)
                        .put("candidate", candJson)
                )
            }

            override fun onIceConnectionChange(state: PeerConnection.IceConnectionState?) {
                Log.i("YuanChengP2P", "ICE state -> $state (session=$currentSessionId)")
                when (state) {
                    PeerConnection.IceConnectionState.CHECKING -> {
                        onState(ConnectionState.ICE_CHECKING, null, "正在执行 ICE 连通性检查")
                    }
                    PeerConnection.IceConnectionState.CONNECTED,
                    PeerConnection.IceConnectionState.COMPLETED -> {
                        onState(ConnectionState.P2P_CONNECTED, null, "P2P 直连已建立（零服务器中继）")
                        queryStats()
                    }
                    PeerConnection.IceConnectionState.FAILED -> {
                        onState(ConnectionState.FAILED, FailureCode.ICE_CHECK_FAILED, "ICE 连通性检查失败（已禁用中继）")
                    }
                    PeerConnection.IceConnectionState.DISCONNECTED -> {
                        onState(ConnectionState.DISCONNECTED, null, "P2P 连接已断开")
                    }
                    else -> {}
                }
            }

            override fun onTrack(transceiver: RtpTransceiver?) {
                val track = transceiver?.receiver?.track()
                Log.i("YuanChengP2P", "onTrack: ${track?.kind()} id=${track?.id()}")
                if (track is VideoTrack) {
                    onState(ConnectionState.STREAMING, null, "正在接收 P2P H.264 画面")
                    onVideoTrack(track)
                }
            }
        })
    }

    fun connectTo(targetDeviceId: String) {
        disconnect()
        currentSessionId = "sess-${System.nanoTime()}"
        currentPeerId = targetDeviceId

        val stun = signaling.stunUrl
        if (stun.isEmpty()) {
            onState(ConnectionState.FAILED, FailureCode.STUN_UNAVAILABLE, "未获取到 STUN 地址")
            return
        }
        onState(ConnectionState.STUN_DISCOVERY, null, "STUN: $stun")

        pc = createPeerConnection(stun)

        pc?.addTransceiver(
            MediaStreamTrack.MediaType.MEDIA_TYPE_VIDEO,
            RtpTransceiver.RtpTransceiverInit(RtpTransceiver.RtpTransceiverDirection.RECV_ONLY)
        )
        dc = pc?.createDataChannel("control", DataChannel.Init())
        pc?.createDataChannel("file-transfer", DataChannel.Init())?.let { bindFileChannel(it) }

        val constraints = MediaConstraints()
        pc?.createOffer(object : SdpObserver {
            override fun onCreateSuccess(sdp: SessionDescription) {
                // Raise WebRTC BWE video bandwidth cap to 25 Mbps for sharp 2K/1080P 60FPS text
                val boosted = sdp.description.replace(
                    Regex("(m=video [^\r\n]+\r\n)"),
                    "$1b=AS:25000\r\n"
                )
                val boostedSdp = SessionDescription(sdp.type, boosted)
                pc?.setLocalDescription(simpleSdpObserver(), boostedSdp)
                signaling.sendJson(
                    JSONObject()
                        .put("type", "sdp_offer")
                        .put("sessionId", currentSessionId)
                        .put("targetDeviceId", currentPeerId)
                        .put("sdp", boosted)
                        .put("sdpType", "offer")
                )
            }
            override fun onCreateFailure(err: String?) {
                onState(ConnectionState.FAILED, FailureCode.MEDIA_NEG_FAILED, err ?: "Offer 创建失败")
            }
            override fun onSetSuccess() {}
            override fun onSetFailure(err: String?) {}
        }, constraints)
    }

    fun handleAnswer(sdp: String) {
        Log.i("YuanChengP2P", "handleAnswer len=${sdp.length}")
        pc?.setRemoteDescription(object : SdpObserver {
            override fun onSetSuccess() {
                Log.i("YuanChengP2P", "handleAnswer setRemoteDescription OK, pending=${pendingCandidates.size}")
                remoteDescSet = true
                pendingCandidates.forEach { pc?.addIceCandidate(it) }
                pendingCandidates.clear()
            }
            override fun onSetFailure(err: String?) {
                Log.e("YuanChengP2P", "handleAnswer setRemoteDescription FAIL: $err")
                onState(ConnectionState.FAILED, FailureCode.MEDIA_NEG_FAILED, err ?: "Answer 设置失败")
            }
            override fun onCreateSuccess(p0: SessionDescription?) {}
            override fun onCreateFailure(p0: String?) {}
        }, SessionDescription(SessionDescription.Type.ANSWER, sdp))
    }

    fun handleRemoteCandidate(candidateJson: String) {
        val obj = JSONObject(candidateJson)
        val candStr = obj.optString("candidate")
        Log.i("YuanChengP2P", "remote ICE cand: $candStr")
        val cand = IceCandidate(
            obj.optString("sdpMid"),
            obj.optInt("sdpMLineIndex"),
            candStr
        )
        if (remoteDescSet) {
            pc?.addIceCandidate(cand)
        } else {
            pendingCandidates.add(cand)
        }
    }

    fun sendControl(obj: JSONObject) {
        val channel = dc ?: return
        if (channel.state() == DataChannel.State.OPEN) {
            val bytes = obj.toString().toByteArray(StandardCharsets.UTF_8)
            channel.send(DataChannel.Buffer(ByteBuffer.wrap(bytes), false))
        }
    }

    fun queryStats() {
        pc?.getStats { report ->
            var fps = 0.0
            var rttMs = 0.0
            var rxKb = 0L
            var path = "P2P"
            for (stat in report.statsMap.values) {
                if (stat.type == "inbound-rtp" && stat.members["kind"] == "video") {
                    (stat.members["framesPerSecond"] as? Number)?.let { fps = it.toDouble() }
                    (stat.members["bytesReceived"] as? Number)?.let { rxKb = it.toLong() / 1024L }
                }
                if (stat.type == "candidate-pair" && stat.members["nominated"] == true) {
                    (stat.members["currentRoundTripTime"] as? Number)?.let { rttMs = it.toDouble() * 1000.0 }
                    val localId = stat.members["localCandidateId"] as? String
                    val remoteId = stat.members["remoteCandidateId"] as? String
                    val lType = report.statsMap[localId]?.members?.get("candidateType") ?: "?"
                    val rType = report.statsMap[remoteId]?.members?.get("candidateType") ?: "?"
                    path = "$lType <-> $rType"
                }
            }
            onStats(fps, rttMs, path, rxKb)
        }
    }

    private fun bindFileChannel(channel: DataChannel) {
        ftDc = channel
        channel.registerObserver(object : DataChannel.Observer {
            override fun onBufferedAmountChange(prev: Long) {}
            override fun onStateChange() {}
            override fun onMessage(buffer: DataChannel.Buffer) {
                val data = ByteArray(buffer.data.remaining())
                buffer.data.get(data)
                if (!buffer.binary) {
                    handleFtJson(String(data, StandardCharsets.UTF_8))
                } else {
                    handleFtBinary(data)
                }
            }
        })
    }

    private fun handleFtJson(raw: String) {
        val obj = try { JSONObject(raw) } catch (_: Exception) { return }
        when (obj.optString("type")) {
            "ls_resp" -> {
                val path = obj.optString("path")
                val arr = obj.optJSONArray("entries") ?: JSONArray()
                val list = mutableListOf<RemoteEntry>()
                for (i in 0 until arr.length()) {
                    val e = arr.getJSONObject(i)
                    list.add(RemoteEntry(e.optString("name"), e.optString("path"), e.optBoolean("isDir"), e.optLong("size")))
                }
                onRemoteDirList(path, list)
            }
            "file_start" -> {
                val id = obj.optString("id")
                val rel = obj.optString("relPath").trimStart('/', '\\')
                val size = obj.optLong("size")
                if (rel.contains("..") || rel.isEmpty()) return
                val root = File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS), "YuanCheng")
                val dest = File(root, rel)
                dest.parentFile?.mkdirs()
                val fos = FileOutputStream(dest)
                synchronized(incomingFiles) {
                    incomingFiles[id] = IncomingFile(rel, size, fos)
                }
                onTransferProgress("接收中: $rel")
            }
            "file_end" -> {
                val id = obj.optString("id")
                val inf = synchronized(incomingFiles) { incomingFiles.remove(id) }
                inf?.let {
                    try { it.fos.close() } catch (_: Exception) {}
                    onTransferProgress("已保存到 Download/YuanCheng/${it.relPath}")
                }
            }
        }
    }

    private fun handleFtBinary(pkt: ByteArray) {
        if (pkt.size < 4) return
        val idLen = ByteBuffer.wrap(pkt, 0, 4).order(ByteOrder.BIG_ENDIAN).int
        if (idLen <= 0 || pkt.size < 4 + idLen) return
        val id = String(pkt, 4, idLen, StandardCharsets.UTF_8)
        val inf = synchronized(incomingFiles) { incomingFiles[id] } ?: return
        inf.fos.write(pkt, 4 + idLen, pkt.size - 4 - idLen)
        inf.written += (pkt.size - 4 - idLen)
        val pct = if (inf.size > 0) (inf.written * 100 / inf.size).toInt() else 100
        onTransferProgress("接收: ${inf.relPath} ($pct%)")
    }

    private fun sendFtJson(obj: JSONObject) {
        val ch = ftDc ?: return
        if (ch.state() == DataChannel.State.OPEN) {
            val bytes = obj.toString().toByteArray(StandardCharsets.UTF_8)
            ch.send(DataChannel.Buffer(ByteBuffer.wrap(bytes), false))
        }
    }

    fun requestListDir(path: String) {
        sendFtJson(JSONObject().put("type", "ls_req").put("path", path))
    }

    fun requestPull(remotePath: String, isDir: Boolean) {
        sendFtJson(JSONObject().put("type", "pull_req").put("path", remotePath).put("isDir", isDir))
    }

    fun sendFiles(uris: List<Uri>) {
        transferExecutor.execute {
            uris.forEach { uri ->
                val doc = DocumentFile.fromSingleUri(context, uri)
                val name = doc?.name ?: "file_${System.currentTimeMillis()}"
                streamUri(uri, name, doc?.length() ?: 0L)
            }
            onTransferProgress("全部文件发送完成（共 ${uris.size} 个）")
        }
    }

    fun sendFolder(treeUri: Uri) {
        transferExecutor.execute {
            val root = DocumentFile.fromTreeUri(context, treeUri) ?: return@execute
            val rootName = root.name ?: "Folder"
            var count = 0
            fun walk(dir: DocumentFile, prefix: String) {
                for (child in dir.listFiles()) {
                    val cname = child.name ?: continue
                    if (child.isDirectory) {
                        walk(child, "$prefix/$cname")
                    } else if (child.isFile) {
                        streamUri(child.uri, "$prefix/$cname", child.length())
                        count++
                    }
                }
            }
            walk(root, rootName)
            onTransferProgress("文件夹直传完成：$rootName（共 $count 个文件）")
        }
    }

    private fun streamUri(uri: Uri, relPath: String, size: Long) {
        val ch = ftDc ?: return
        if (ch.state() != DataChannel.State.OPEN) {
            onTransferProgress("传输通道未就绪")
            return
        }
        val idBytes = ByteArray(8).also { SecureRandom().nextBytes(it) }
        val id = idBytes.joinToString("") { "%02x".format(it) }
        sendFtJson(JSONObject().put("type", "file_start").put("id", id).put("relPath", relPath).put("size", size))

        val idRaw = id.toByteArray(StandardCharsets.UTF_8)
        val buf = ByteArray(64 * 1024)
        var sent = 0L
        context.contentResolver.openInputStream(uri)?.use { ins ->
            while (true) {
                val n = ins.read(buf)
                if (n <= 0) break
                while (ch.bufferedAmount() > 1024 * 1024) {
                    Thread.sleep(5)
                }
                val pkt = ByteBuffer.allocate(4 + idRaw.size + n).order(ByteOrder.BIG_ENDIAN)
                pkt.putInt(idRaw.size)
                pkt.put(idRaw)
                pkt.put(buf, 0, n)
                pkt.flip()
                ch.send(DataChannel.Buffer(pkt, true))
                sent += n
                val pct = if (size > 0) (sent * 100 / size).toInt() else 100
                onTransferProgress("发送: $relPath ($pct%)")
            }
        }
        sendFtJson(JSONObject().put("type", "file_end").put("id", id))
    }

    fun handleIncomingOffer(sessionId: String, fromDeviceId: String, sdp: String) {
        val projData = mediaProjectionData
        if (projData == null) {
            onState(ConnectionState.FAILED, FailureCode.CAPTURE_PERMISSION, "未开启被控屏幕共享权限，请在「我的」页面授权")
            signaling.sendJson(
                JSONObject()
                    .put("type", "disconnect_peer")
                    .put("sessionId", sessionId)
                    .put("targetDeviceId", fromDeviceId)
            )
            return
        }
        val stun = signaling.stunUrl
        if (stun.isEmpty()) {
            onState(ConnectionState.FAILED, FailureCode.STUN_UNAVAILABLE, "未获取到 STUN 地址")
            return
        }

        disconnect()
        currentSessionId = sessionId
        currentPeerId = fromDeviceId

        val svcIntent = Intent(context, ScreenCaptureService::class.java)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            context.startForegroundService(svcIntent)
        } else {
            context.startService(svcIntent)
        }

        onState(ConnectionState.STUN_DISCOVERY, null, "收到远控请求，正在初始化屏幕共享 (STUN: $stun)")
        val peer = createPeerConnection(stun)
        pc = peer
        if (peer == null) {
            onState(ConnectionState.FAILED, FailureCode.SIGNALING_FAILED, "创建 PeerConnection 失败")
            return
        }

        try {
            val capturer = ScreenCapturerAndroid(projData, object : MediaProjection.Callback() {
                override fun onStop() {
                    disconnect()
                }
            })
            videoCapturer = capturer
            val sth = SurfaceTextureHelper.create("CaptureThread", eglBase.eglBaseContext)
            surfaceTextureHelper = sth
            val vSource = factory.createVideoSource(true)
            videoSource = vSource
            capturer.initialize(sth, context, vSource.capturerObserver)

            val dm = context.resources.displayMetrics
            val maxDim = 1280
            val scale = minOf(1.0f, maxDim.toFloat() / maxOf(dm.widthPixels, dm.heightPixels))
            val capW = ((dm.widthPixels * scale).toInt() / 2) * 2
            val capH = ((dm.heightPixels * scale).toInt() / 2) * 2
            capturer.startCapture(maxOf(capW, 360), maxOf(capH, 640), 30)

            val vTrack = factory.createVideoTrack("android-screen", vSource)
            localVideoTrack = vTrack
            peer.addTrack(vTrack)
        } catch (e: Exception) {
            mediaProjectionData = null
            onState(ConnectionState.FAILED, FailureCode.CAPTURE_PERMISSION, "屏幕采集启动失败，请重新授权屏幕共享: ${e.message}")
            disconnect()
            return
        }

        peer.setRemoteDescription(object : SdpObserver {
            override fun onCreateSuccess(p0: SessionDescription?) {}
            override fun onCreateFailure(p0: String?) {}
            override fun onSetFailure(err: String?) {
                onState(ConnectionState.FAILED, FailureCode.SIGNALING_FAILED, "设置远端 Offer 失败: $err")
            }
            override fun onSetSuccess() {
                remoteDescSet = true
                pendingCandidates.forEach { peer.addIceCandidate(it) }
                pendingCandidates.clear()

                peer.createAnswer(object : SdpObserver {
                    override fun onSetSuccess() {}
                    override fun onSetFailure(p0: String?) {}
                    override fun onCreateFailure(err: String?) {
                        onState(ConnectionState.FAILED, FailureCode.SIGNALING_FAILED, "生成 Answer 失败: $err")
                    }
                    override fun onCreateSuccess(ansSdp: SessionDescription) {
                        peer.setLocalDescription(simpleSdpObserver(), ansSdp)
                        signaling.sendJson(
                            JSONObject()
                                .put("type", "sdp_answer")
                                .put("sessionId", currentSessionId)
                                .put("targetDeviceId", currentPeerId)
                                .put("sdp", ansSdp.description)
                        )
                        onState(ConnectionState.STREAMING, null, "正在共享本机屏幕（零中继 P2P）")
                    }
                }, MediaConstraints())
            }
        }, SessionDescription(SessionDescription.Type.OFFER, sdp))
    }

    fun disconnect() {
        remoteDescSet = false
        pendingCandidates.clear()
        try { videoCapturer?.stopCapture() } catch (_: Exception) {}
        try { videoCapturer?.dispose() } catch (_: Exception) {}
        videoCapturer = null
        try { localVideoTrack?.dispose() } catch (_: Exception) {}
        localVideoTrack = null
        try { videoSource?.dispose() } catch (_: Exception) {}
        videoSource = null
        try { surfaceTextureHelper?.dispose() } catch (_: Exception) {}
        surfaceTextureHelper = null
        try { context.stopService(Intent(context, ScreenCaptureService::class.java)) } catch (_: Exception) {}
        ftDc?.close()
        ftDc = null
        dc?.close()
        dc = null
        pc?.close()
        pc = null
        if (currentPeerId.isNotEmpty()) {
            signaling.sendJson(
                JSONObject()
                    .put("type", "disconnect_peer")
                    .put("sessionId", currentSessionId)
                    .put("targetDeviceId", currentPeerId)
            )
            currentPeerId = ""
        }
    }

    private fun simpleSdpObserver() = object : SdpObserver {
        override fun onCreateSuccess(p0: SessionDescription?) {}
        override fun onSetSuccess() {}
        override fun onCreateFailure(p0: String?) {}
        override fun onSetFailure(p0: String?) {}
    }
}
