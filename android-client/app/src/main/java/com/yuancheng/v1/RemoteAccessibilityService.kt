package com.yuancheng.v1

import android.accessibilityservice.AccessibilityService
import android.accessibilityservice.GestureDescription
import android.graphics.Path
import android.os.Bundle
import android.view.accessibility.AccessibilityEvent
import android.view.accessibility.AccessibilityNodeInfo
import org.json.JSONObject

class RemoteAccessibilityService : AccessibilityService() {
    companion object {
        @Volatile
        var instance: RemoteAccessibilityService? = null
    }

    private var dragPath: Path? = null
    private var dragLastX = 0f
    private var dragLastY = 0f

    override fun onServiceConnected() {
        super.onServiceConnected()
        instance = this
    }

    override fun onDestroy() {
        super.onDestroy()
        if (instance === this) instance = null
    }

    override fun onAccessibilityEvent(event: AccessibilityEvent?) {}
    override fun onInterrupt() {}

    fun handleInput(rawJson: String) {
        val obj = try { JSONObject(rawJson) } catch (_: Exception) { return }
        val dm = resources.displayMetrics
        val w = dm.widthPixels.toFloat().coerceAtLeast(1f)
        val h = dm.heightPixels.toFloat().coerceAtLeast(1f)
        val x = (obj.optDouble("x", 0.5) * w).toFloat().coerceIn(0f, w - 1f)
        val y = (obj.optDouble("y", 0.5) * h).toFloat().coerceIn(0f, h - 1f)

        when (obj.optString("action")) {
            "mouse_click" -> {
                if (obj.optString("button") == "right") {
                    performGlobalAction(GLOBAL_ACTION_BACK)
                } else {
                    dispatchTap(x, y, 50L)
                }
            }
            "mouse_dblclick" -> {
                dispatchTap(x, y, 40L)
                android.os.Handler(mainLooper).postDelayed({ dispatchTap(x, y, 40L) }, 90L)
            }
            "mouse_down" -> {
                dragPath = Path().apply { moveTo(x, y) }
                dragLastX = x
                dragLastY = y
            }
            "mouse_move" -> {
                dragPath?.lineTo(x, y)
                dragLastX = x
                dragLastY = y
            }
            "mouse_up" -> {
                val p = dragPath
                dragPath = null
                if (p != null) {
                    val dist = kotlin.math.hypot((x - dragLastX).toDouble(), (y - dragLastY).toDouble())
                    if (dist < 4 && obj.optString("button") == "right") {
                        performGlobalAction(GLOBAL_ACTION_BACK)
                    } else {
                        p.lineTo(x, y)
                        dispatchStroke(p, 180L)
                    }
                }
            }
            "mouse_wheel" -> {
                val delta = obj.optInt("delta", 0)
                val dy = if (delta > 0) -320f else 320f
                val p = Path().apply {
                    moveTo(w / 2f, h / 2f)
                    lineTo(w / 2f, (h / 2f + dy).coerceIn(50f, h - 50f))
                }
                dispatchStroke(p, 200L)
            }
            "key_tap" -> {
                when (obj.optString("key").lowercase()) {
                    "escape", "esc" -> performGlobalAction(GLOBAL_ACTION_BACK)
                    "win", "lwin", "meta" -> performGlobalAction(GLOBAL_ACTION_HOME)
                    "tab" -> performGlobalAction(GLOBAL_ACTION_RECENTS)
                }
            }
            "type_text" -> {
                val txt = obj.optString("text")
                if (txt.isNotEmpty()) {
                    val focused = rootInActiveWindow?.findFocus(AccessibilityNodeInfo.FOCUS_INPUT)
                    if (focused != null) {
                        val existing = focused.text?.toString() ?: ""
                        val args = Bundle().apply {
                            putCharSequence(AccessibilityNodeInfo.ACTION_ARGUMENT_SET_TEXT_CHARSEQUENCE, existing + txt)
                        }
                        focused.performAction(AccessibilityNodeInfo.ACTION_SET_TEXT, args)
                    }
                }
            }
        }
    }

    private fun dispatchTap(x: Float, y: Float, durMs: Long) {
        val p = Path().apply { moveTo(x, y) }
        dispatchStroke(p, durMs)
    }

    private fun dispatchStroke(path: Path, durMs: Long) {
        val stroke = GestureDescription.StrokeDescription(path, 0L, durMs.coerceAtLeast(20L))
        val gesture = GestureDescription.Builder().addStroke(stroke).build()
        dispatchGesture(gesture, null, null)
    }
}
