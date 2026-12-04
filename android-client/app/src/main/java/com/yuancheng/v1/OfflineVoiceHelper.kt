package com.yuancheng.v1

import android.content.Context
import android.os.Handler
import android.os.Looper
import org.json.JSONObject
import org.vosk.Model
import org.vosk.Recognizer
import org.vosk.android.RecognitionListener
import org.vosk.android.SpeechService
import org.vosk.android.StorageService

class OfflineVoiceHelper(private val context: Context) {
    private val mainHandler = Handler(Looper.getMainLooper())
    private var model: Model? = null
    private var speechService: SpeechService? = null
    private var loading = false

    fun start(
        onStatus: (String) -> Unit,
        onPartial: (String) -> Unit,
        onFinal: (String) -> Unit,
        onError: (String) -> Unit
    ) {
        val m = model
        if (m != null) {
            beginListening(m, onStatus, onPartial, onFinal, onError)
            return
        }
        if (loading) return
        loading = true
        onStatus("正在加载离线中文语音模型（首次约 2 秒）...")
        StorageService.unpack(
            context,
            "model-cn",
            "model-cn",
            { loaded ->
                loading = false
                model = loaded
                mainHandler.post {
                    beginListening(loaded, onStatus, onPartial, onFinal, onError)
                }
            },
            { ex ->
                loading = false
                mainHandler.post {
                    onError("语音模型加载失败：${ex.message}")
                }
            }
        )
    }

    private fun beginListening(
        m: Model,
        onStatus: (String) -> Unit,
        onPartial: (String) -> Unit,
        onFinal: (String) -> Unit,
        onError: (String) -> Unit
    ) {
        stop()
        try {
            val rec = Recognizer(m, 16000.0f)
            val svc = SpeechService(rec, 16000.0f)
            speechService = svc
            onStatus("正在聆听，请说话...")
            svc.startListening(object : RecognitionListener {
                override fun onPartialResult(hypothesis: String?) {
                    val txt = cleanCjkSpaces(parseJsonField(hypothesis, "partial"))
                    if (txt.isNotEmpty()) {
                        mainHandler.post { onPartial(txt) }
                    }
                }

                override fun onResult(hypothesis: String?) {
                    val txt = cleanCjkSpaces(parseJsonField(hypothesis, "text"))
                    if (txt.isNotEmpty()) {
                        mainHandler.post { onFinal(txt) }
                    }
                }

                override fun onFinalResult(hypothesis: String?) {
                    val txt = cleanCjkSpaces(parseJsonField(hypothesis, "text"))
                    if (txt.isNotEmpty()) {
                        mainHandler.post { onFinal(txt) }
                    }
                }

                override fun onError(e: Exception?) {
                    mainHandler.post { onError("识别出错：${e?.message}") }
                }

                override fun onTimeout() {
                    mainHandler.post { onStatus("识别超时") }
                }
            })
        } catch (e: Exception) {
            onError("启动麦克风失败：${e.message}")
        }
    }

    fun stop() {
        try {
            speechService?.stop()
            speechService?.shutdown()
        } catch (_: Exception) {
        }
        speechService = null
    }

    private fun parseJsonField(raw: String?, field: String): String {
        if (raw.isNullOrBlank()) return ""
        return try {
            JSONObject(raw).optString(field, "").trim()
        } catch (_: Exception) {
            ""
        }
    }

    private fun cleanCjkSpaces(s: String): String {
        return s.replace(Regex("(?<=[\\u4e00-\\u9fa5])\\s+(?=[\\u4e00-\\u9fa5])"), "").trim()
    }
}
