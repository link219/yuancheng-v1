package com.yuancheng.v1

import android.Manifest
import android.content.Context
import android.content.Intent
import android.content.pm.ActivityInfo
import android.content.pm.PackageManager
import android.graphics.Color
import android.graphics.drawable.GradientDrawable
import android.media.projection.MediaProjectionManager
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.provider.Settings
import androidx.core.content.ContextCompat
import android.text.Editable
import android.text.TextWatcher
import android.view.*
import android.view.inputmethod.EditorInfo
import android.view.inputmethod.InputMethodManager
import android.widget.*
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AlertDialog
import androidx.appcompat.app.AppCompatActivity
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.view.WindowInsetsControllerCompat
import org.json.JSONArray
import org.json.JSONObject
import org.webrtc.EglBase
import org.webrtc.RendererCommon
import org.webrtc.SurfaceViewRenderer
import kotlin.math.hypot

class MainActivity : AppCompatActivity() {
    private lateinit var eglBase: EglBase
    private lateinit var signaling: SignalingClient
    private lateinit var p2p: WebRtcP2PClient
    private lateinit var voiceHelper: OfflineVoiceHelper

    private val mainHandler = Handler(Looper.getMainLooper())
    private val stateHistory = mutableListOf<StateEvent>()

    private lateinit var rootFlipper: ViewFlipper
    private var serverUrlValue: String = "http://8.130.208.84:8443"
    private lateinit var userInput: EditText
    private lateinit var passInput: EditText
    private lateinit var stateText: TextView
    private lateinit var deviceContainer: LinearLayout
    private lateinit var accountSummaryText: TextView
    private lateinit var myAccountPage: LinearLayout
    private lateinit var myAccountUserText: TextView
    private lateinit var myAccountDeviceText: TextView
    private lateinit var devicesScroll: ScrollView
    private var hostPermStatusText: TextView? = null

    private lateinit var remoteFrame: FrameLayout
    private lateinit var surfaceView: SurfaceViewRenderer
    private lateinit var hudText: TextView
    private lateinit var cursorView: View
    private lateinit var virtualMouseBox: LinearLayout

    // UU-style right sidebar & drawers
    private lateinit var rightSidebar: LinearLayout
    private lateinit var opsDrawer: ScrollView
    private lateinit var keyboardDrawer: LinearLayout
    private lateinit var transferDrawer: LinearLayout
    private lateinit var transferStatusText: TextView
    private lateinit var transferDirList: LinearLayout
    private lateinit var transferPathInput: EditText
    private lateinit var imeDirectView: View
    private lateinit var kbTabContent: FrameLayout
    private lateinit var tabIme: TextView
    private lateinit var tabShortcuts: TextView
    private lateinit var tabPcKb: TextView

    private var videoWidth = 1920
    private var videoHeight = 1080
    private var zoomScale = 1f
    private var panX = 0f
    private var panY = 0f

    private var touchMode = "direct" // "direct" | "pointer"
    private var virtualMouseEnabled = false
    private var fileDragLocked = false
    private var viewOnly = false
    private var isLandscape = true
    private var cursorNormX = 0.5
    private var cursorNormY = 0.5

    // PC virtual keyboard modifier state
    private var comboMode = false
    private val activeMods = mutableSetOf<String>()
    private var activeTargetId: String? = null
    private var p2pRetryCount = 0
    private var pendingRegisterNotice = false

    private var statsTimer: Runnable? = null

    private val pickFilesLauncher = registerForActivityResult(ActivityResultContracts.OpenMultipleDocuments()) { uris ->
        if (!uris.isNullOrEmpty()) {
            p2p.sendFiles(uris)
        }
    }

    private val pickFolderLauncher = registerForActivityResult(ActivityResultContracts.OpenDocumentTree()) { treeUri ->
        if (treeUri != null) {
            p2p.sendFolder(treeUri)
        }
    }

    private val screenCaptureLauncher = registerForActivityResult(ActivityResultContracts.StartActivityForResult()) { res ->
        if (res.resultCode == RESULT_OK && res.data != null) {
            p2p.setMediaProjectionData(res.data)
            updateHostPermStatus()
            Toast.makeText(this, "屏幕共享权限已开启，本机可被远程控制", Toast.LENGTH_SHORT).show()
        } else {
            Toast.makeText(this, "未授予屏幕共享权限", Toast.LENGTH_SHORT).show()
        }
    }

    private val micPermLauncher = registerForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
        if (granted) {
            showOfflineVoiceDialog()
        } else {
            Toast.makeText(this, "需要麦克风权限才能使用语音输入", Toast.LENGTH_SHORT).show()
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        eglBase = EglBase.create()
        voiceHelper = OfflineVoiceHelper(this)

        rootFlipper = ViewFlipper(this)
        setContentView(rootFlipper)

        buildLoginView()
        buildDevicesView()
        buildRemoteView()
        buildRegisterView()

        signaling = SignalingClient(
            context = this,
            onState = { st, code, detail -> updateState(st, code, detail) },
            onDevices = { devs -> mainHandler.post { renderDevices(devs) } },
            onOffer = { sid, fromId, sdp -> p2p.handleIncomingOffer(sid, fromId, sdp) },
            onAnswer = { _, _, sdp -> p2p.handleAnswer(sdp) },
            onIceCandidate = { _, _, cand -> p2p.handleRemoteCandidate(cand) },
            onDisconnectPeer = { mainHandler.post { exitRemoteView() } },
            onConnectError = { code, msg ->
                mainHandler.post {
                    showFailureDialog(code, msg)
                    exitRemoteView()
                }
            }
        )

        p2p = WebRtcP2PClient(
            context = this,
            eglBase = eglBase,
            signaling = signaling,
            onState = { st, code, detail -> updateState(st, code, detail) },
            onVideoTrack = { track ->
                mainHandler.post {
                    track.setEnabled(true)
                    track.addSink(surfaceView)
                    surfaceView.visibility = View.VISIBLE
                    surfaceView.requestLayout()
                }
            },
            onStats = { fps, rttMs, path, rxKb ->
                mainHandler.post {
                    hudText.text = "P2P($path) · ${fps.toInt()} FPS · ${rxKb} KB · ${rttMs.toInt()} ms · 零中继"
                }
            },
            onTransferProgress = { msg ->
                mainHandler.post {
                    if (::transferStatusText.isInitialized) {
                        transferStatusText.text = msg
                    }
                }
            },
            onRemoteDirList = { path, entries ->
                mainHandler.post {
                    renderRemoteDir(path, entries)
                }
            }
        )
        val prefs = getSharedPreferences("yuancheng_v1", Context.MODE_PRIVATE)
        val savedUser = prefs.getString("saved_user", "") ?: ""
        val savedPass = prefs.getString("saved_pass", "") ?: ""
        val autoLogin = prefs.getBoolean("auto_login", false)
        userInput.setText(savedUser)
        passInput.setText(savedPass)
        if (autoLogin && savedUser.isNotEmpty() && savedPass.isNotEmpty()) {
            signaling.connect(serverUrlValue, savedUser, savedPass, false)
        }
    }

    private fun roundedBg(colorHex: String, radiusDp: Float = 10f): GradientDrawable {
        return GradientDrawable().apply {
            setColor(Color.parseColor(colorHex))
            cornerRadius = radiusDp * resources.displayMetrics.density
        }
    }

    private fun buildLoginView() {
        val outer = FrameLayout(this).apply {
            setBackgroundColor(Color.parseColor("#F5F7FB"))
        }
        val layout = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER_HORIZONTAL
            setPadding(64, 160, 64, 64)
        }
        val logoRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER
            setPadding(0, 0, 0, 72)
        }
        val iconView = TextView(this).apply {
            text = "远"
            textSize = 22f
            gravity = Gravity.CENTER
            setTextColor(Color.WHITE)
            background = roundedBg("#2563EB", 12f)
            layoutParams = LinearLayout.LayoutParams(110, 110).apply { marginEnd = 24 }
        }
        val title = TextView(this).apply {
            text = "个人远控"
            textSize = 28f
            setTypeface(null, android.graphics.Typeface.BOLD)
            setTextColor(Color.parseColor("#0F172A"))
            // Long-press title if ever needing to change server URL
            setOnLongClickListener {
                val input = EditText(this@MainActivity).apply { setText(serverUrlValue) }
                AlertDialog.Builder(this@MainActivity)
                    .setTitle("服务器地址设置")
                    .setView(input)
                    .setPositiveButton("保存") { _, _ -> serverUrlValue = input.text.toString().trim() }
                    .setNegativeButton("取消", null)
                    .show()
                true
            }
        }
        logoRow.addView(iconView)
        logoRow.addView(title)

        userInput = EditText(this).apply {
            hint = "请输入用户名"
            setTextColor(Color.parseColor("#0F172A"))
            setHintTextColor(Color.parseColor("#94A3B8"))
            background = roundedBg("#FFFFFF", 14f)
            setPadding(40, 32, 40, 32)
            textSize = 16f
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = 24
            }
        }
        passInput = EditText(this).apply {
            hint = "请输入密码"
            inputType = android.text.InputType.TYPE_CLASS_TEXT or android.text.InputType.TYPE_TEXT_VARIATION_PASSWORD
            setTextColor(Color.parseColor("#0F172A"))
            setHintTextColor(Color.parseColor("#94A3B8"))
            background = roundedBg("#FFFFFF", 14f)
            setPadding(40, 32, 40, 32)
            textSize = 16f
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = 40
            }
        }
        val btnLogin = Button(this).apply {
            text = "登录"
            textSize = 16f
            setTextColor(Color.WHITE)
            background = roundedBg("#2563EB", 14f)
            setPadding(0, 28, 0, 28)
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = 20
            }
            setOnClickListener {
                signaling.connect(serverUrlValue, userInput.text.toString(), passInput.text.toString(), false)
            }
        }
        val btnReg = Button(this).apply {
            text = "注册新账号"
            textSize = 16f
            setTextColor(Color.parseColor("#2563EB"))
            background = roundedBg("#E0ECFF", 14f)
            setPadding(0, 28, 0, 28)
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = 32
            }
            setOnClickListener {
                rootFlipper.displayedChild = 3
            }
        }
        val hintNote = TextView(this).apply {
            text = "纯 P2P 直连 · 零中继 · 账号设备隔离"
            textSize = 12f
            setTextColor(Color.parseColor("#94A3B8"))
        }

        layout.addView(logoRow)
        layout.addView(userInput)
        layout.addView(passInput)
        layout.addView(btnLogin)
        layout.addView(btnReg)
        layout.addView(hintNote)
        outer.addView(layout)
        rootFlipper.addView(outer)
    }

    private fun buildDevicesView() {
        val root = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundColor(Color.parseColor("#F5F7FB"))
        }
        val topBar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(44, 72, 44, 24)
        }
        val headerTitle = TextView(this).apply {
            text = "可控设备"
            textSize = 26f
            setTypeface(null, android.graphics.Typeface.BOLD)
            setTextColor(Color.parseColor("#0F172A"))
            layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        }
        stateText = TextView(this).apply {
            text = "OFFLINE"
            textSize = 12f
            setTextColor(Color.parseColor("#2563EB"))
            background = roundedBg("#E0ECFF", 18f)
            setPadding(24, 10, 24, 10)
        }
        topBar.addView(headerTitle)
        topBar.addView(stateText)

        devicesScroll = ScrollView(this).apply { setPadding(36, 0, 36, 16) }
        deviceContainer = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        devicesScroll.addView(deviceContainer)

        // "我的" Account Center page (shows logged-in status, Switch Account, Logout)
        myAccountPage = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER_HORIZONTAL
            setPadding(48, 48, 48, 48)
            visibility = View.GONE
        }
        val profileCard = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER_HORIZONTAL
            background = roundedBg("#FFFFFF", 16f)
            setPadding(48, 56, 48, 56)
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = 36
            }
        }
        val avatar = TextView(this).apply {
            text = "👤"
            textSize = 32f
            gravity = Gravity.CENTER
            background = roundedBg("#2563EB", 40f)
            layoutParams = LinearLayout.LayoutParams(140, 140).apply { bottomMargin = 24 }
        }
        myAccountUserText = TextView(this).apply {
            text = "未登录"
            textSize = 22f
            setTypeface(null, android.graphics.Typeface.BOLD)
            setTextColor(Color.parseColor("#0F172A"))
        }
        val loggedStatusPill = TextView(this).apply {
            text = "● 已登录 · 在线"
            textSize = 12f
            setTextColor(Color.parseColor("#16A34A"))
            background = roundedBg("#DCFCE7", 14f)
            setPadding(24, 8, 24, 8)
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = 16
                bottomMargin = 20
            }
        }
        myAccountDeviceText = TextView(this).apply {
            text = "本机：${android.os.Build.MANUFACTURER} ${android.os.Build.MODEL}"
            textSize = 12f
            setTextColor(Color.parseColor("#64748B"))
        }
        profileCard.addView(avatar)
        profileCard.addView(myAccountUserText)
        profileCard.addView(loggedStatusPill)
        profileCard.addView(myAccountDeviceText)

        val btnSwitchAcc = Button(this).apply {
            text = "切换账号"
            textSize = 15f
            setTextColor(Color.WHITE)
            background = roundedBg("#2563EB", 14f)
            setPadding(0, 26, 0, 26)
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = 20
            }
            setOnClickListener {
                getSharedPreferences("yuancheng_v1", Context.MODE_PRIVATE).edit()
                    .putBoolean("auto_login", false)
                    .apply()
                signaling.logout()
                rootFlipper.displayedChild = 0
            }
        }
        val btnLogoutAcc = Button(this).apply {
            text = "退出登录"
            textSize = 15f
            setTextColor(Color.parseColor("#DC2626"))
            background = roundedBg("#FEE2E2", 14f)
            setPadding(0, 26, 0, 26)
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            setOnClickListener {
                getSharedPreferences("yuancheng_v1", Context.MODE_PRIVATE).edit()
                    .putBoolean("auto_login", false)
                    .putString("saved_pass", "")
                    .apply()
                passInput.setText("")
                signaling.logout()
                rootFlipper.displayedChild = 0
            }
        }
        val hostPermCard = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = roundedBg("#FFFFFF", 18f)
            setPadding(40, 32, 40, 32)
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = 24
            }
        }
        val hostPermTitle = TextView(this).apply {
            text = "被控端权限（电脑 / 手机远控本机）"
            textSize = 15f
            setTypeface(null, android.graphics.Typeface.BOLD)
            setTextColor(Color.parseColor("#0F172A"))
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = 10
            }
        }
        hostPermStatusText = TextView(this).apply {
            textSize = 12f
            setTextColor(Color.parseColor("#475569"))
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = 18
            }
        }
        val btnScreenSharePerm = Button(this).apply {
            text = "开启被控屏幕共享"
            textSize = 14f
            setTextColor(Color.WHITE)
            background = roundedBg("#0284C7", 12f)
            setPadding(0, 20, 0, 20)
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = 14
            }
            setOnClickListener {
                val mpm = getSystemService(Context.MEDIA_PROJECTION_SERVICE) as MediaProjectionManager
                screenCaptureLauncher.launch(mpm.createScreenCaptureIntent())
            }
        }
        val btnAccPerm = Button(this).apply {
            text = "开启远程触控权限（无障碍）"
            textSize = 14f
            setTextColor(Color.parseColor("#0F172A"))
            background = roundedBg("#E2E8F0", 12f)
            setPadding(0, 20, 0, 20)
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            setOnClickListener {
                Toast.makeText(this@MainActivity, "请在无障碍设置中找到「YuanCheng V1 远程触控」并开启", Toast.LENGTH_LONG).show()
                startActivity(Intent(Settings.ACTION_ACCESSIBILITY_SETTINGS))
            }
        }
        hostPermCard.addView(hostPermTitle)
        hostPermCard.addView(hostPermStatusText)
        hostPermCard.addView(btnScreenSharePerm)
        hostPermCard.addView(btnAccPerm)

        myAccountPage.addView(profileCard)
        myAccountPage.addView(hostPermCard)
        myAccountPage.addView(btnSwitchAcc)
        myAccountPage.addView(btnLogoutAcc)
        updateHostPermStatus()

        // Bottom tab bar: 我的设备 | 我的
        val bottomNav = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            setBackgroundColor(Color.WHITE)
            setPadding(0, 18, 0, 26)
        }
        lateinit var navDevices: TextView
        navDevices = TextView(this).apply {
            text = "🖥  我的设备"
            textSize = 13f
            gravity = Gravity.CENTER
            setTypeface(null, android.graphics.Typeface.BOLD)
            setTextColor(Color.parseColor("#2563EB"))
            layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
            setOnClickListener {
                headerTitle.text = "可控设备"
                devicesScroll.visibility = View.VISIBLE
                myAccountPage.visibility = View.GONE
                navDevices.setTextColor(Color.parseColor("#2563EB"))
                navDevices.setTypeface(null, android.graphics.Typeface.BOLD)
                accountSummaryText.setTextColor(Color.parseColor("#64748B"))
                accountSummaryText.setTypeface(null, android.graphics.Typeface.NORMAL)
            }
        }
        accountSummaryText = TextView(this).apply {
            text = "👤 我的"
            textSize = 13f
            gravity = Gravity.CENTER
            setTextColor(Color.parseColor("#64748B"))
            layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
            setOnClickListener {
                headerTitle.text = "个人中心"
                myAccountUserText.text = userInput.text.toString().trim().ifEmpty { "已登录" }
                myAccountDeviceText.text = "本机：${android.os.Build.MANUFACTURER} ${android.os.Build.MODEL} (${signaling.deviceId})"
                devicesScroll.visibility = View.GONE
                myAccountPage.visibility = View.VISIBLE
                accountSummaryText.setTextColor(Color.parseColor("#2563EB"))
                accountSummaryText.setTypeface(null, android.graphics.Typeface.BOLD)
                navDevices.setTextColor(Color.parseColor("#64748B"))
                navDevices.setTypeface(null, android.graphics.Typeface.NORMAL)
            }
        }
        bottomNav.addView(navDevices)
        bottomNav.addView(accountSummaryText)

        val centerWrap = FrameLayout(this)
        centerWrap.addView(devicesScroll, FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT))
        centerWrap.addView(myAccountPage, FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT))

        root.addView(topBar)
        root.addView(centerWrap, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f))
        root.addView(bottomNav)
        rootFlipper.addView(root)
    }

    private fun buildRemoteView() {
        remoteFrame = FrameLayout(this).apply { setBackgroundColor(Color.BLACK) }

        surfaceView = SurfaceViewRenderer(this).apply {
            init(eglBase.eglBaseContext, object : RendererCommon.RendererEvents {
                override fun onFirstFrameRendered() {}
                override fun onFrameResolutionChanged(w: Int, h: Int, rotation: Int) {
                    if (w > 0 && h > 0) {
                        videoWidth = w
                        videoHeight = h
                    }
                }
            })
            setScalingType(RendererCommon.ScalingType.SCALE_ASPECT_FIT)
            setEnableHardwareScaler(false)
        }
        remoteFrame.addView(surfaceView, FrameLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT, Gravity.CENTER))

        // Virtual mouse pointer for pointer mode
        cursorView = View(this).apply {
            background = GradientDrawable().apply {
                shape = GradientDrawable.OVAL
                setColor(Color.parseColor("#BB3B82F6"))
                setStroke(4, Color.WHITE)
            }
            visibility = View.GONE
        }
        remoteFrame.addView(cursorView, FrameLayout.LayoutParams(28, 28))

        // Top minimal status pill
        hudText = TextView(this).apply {
            text = "正在协商 P2P..."
            setTextColor(Color.WHITE)
            background = roundedBg("#990F172A", 16f)
            setPadding(24, 8, 24, 8)
            textSize = 11f
        }
        remoteFrame.addView(hudText, FrameLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT, Gravity.TOP or Gravity.CENTER_HORIZONTAL).apply {
            topMargin = 12
        })

        buildRightSidebar()
        buildOpsDrawer()
        buildKeyboardDrawer()
        buildTransferDrawer()
        buildVirtualMouseWidget()

        attachTouchController(remoteFrame)
        rootFlipper.addView(remoteFrame)
    }

    private fun buildTransferDrawer() {
        transferDrawer = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = roundedBg("#EE1E293B", 16f)
            visibility = View.GONE
            setPadding(24, 20, 24, 20)
        }
        val header = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        header.addView(TextView(this).apply {
            text = "📁 P2P 文件与文件夹直传"
            textSize = 15f
            setTypeface(null, android.graphics.Typeface.BOLD)
            setTextColor(Color.WHITE)
            layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        })
        header.addView(TextView(this).apply {
            text = "✕"
            textSize = 18f
            setTextColor(Color.parseColor("#CBD5E1"))
            setPadding(16, 4, 8, 4)
            setOnClickListener { transferDrawer.visibility = View.GONE }
        })
        transferDrawer.addView(header)

        val btnRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, 14, 0, 10)
        }
        btnRow.addView(Button(this).apply {
            text = "传文件给电脑"
            textSize = 12f
            setTextColor(Color.WHITE)
            background = roundedBg("#2563EB", 10f)
            layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = 10 }
            setOnClickListener { pickFilesLauncher.launch(arrayOf("*/*")) }
        })
        btnRow.addView(Button(this).apply {
            text = "传整个文件夹"
            textSize = 12f
            setTextColor(Color.WHITE)
            background = roundedBg("#2563EB", 10f)
            layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
            setOnClickListener { pickFolderLauncher.launch(null) }
        })
        transferDrawer.addView(btnRow)

        transferStatusText = TextView(this).apply {
            text = "就绪（下载文件保存在 Download/YuanCheng）"
            textSize = 12f
            setTextColor(Color.parseColor("#93C5FD"))
            setPadding(0, 4, 0, 12)
        }
        transferDrawer.addView(transferStatusText)

        val pathRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        transferPathInput = EditText(this).apply {
            hint = "电脑路径（留空默认桌面）"
            textSize = 12f
            setTextColor(Color.WHITE)
            setHintTextColor(Color.parseColor("#94A3B8"))
            background = roundedBg("#0F172A", 8f)
            setPadding(16, 10, 16, 10)
            layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = 8 }
        }
        pathRow.addView(transferPathInput)
        pathRow.addView(Button(this).apply {
            text = "浏览"
            textSize = 12f
            setOnClickListener { p2p.requestListDir(transferPathInput.text.toString()) }
        })
        transferDrawer.addView(pathRow)

        val scroll = ScrollView(this).apply { setPadding(0, 10, 0, 0) }
        transferDirList = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        scroll.addView(transferDirList)
        transferDrawer.addView(scroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f))

        val lp = FrameLayout.LayoutParams((resources.displayMetrics.widthPixels * 0.65).toInt().coerceAtLeast(620), ViewGroup.LayoutParams.MATCH_PARENT, Gravity.END).apply {
            rightMargin = 130
        }
        remoteFrame.addView(transferDrawer, lp)
    }

    private fun renderRemoteDir(path: String, entries: List<RemoteEntry>) {
        transferPathInput.setText(path)
        transferDirList.removeAllViews()
        entries.forEach { e ->
            val row = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setPadding(8, 10, 8, 10)
            }
            val label = TextView(this).apply {
                text = (if (e.isDir) "📁 " else "📄 ") + e.name
                textSize = 13f
                setTextColor(Color.WHITE)
                layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
                if (e.isDir) {
                    setOnClickListener { p2p.requestListDir(e.path) }
                }
            }
            val dlBtn = Button(this).apply {
                text = if (e.isDir) "下载文件夹" else "下载"
                textSize = 11f
                setOnClickListener { p2p.requestPull(e.path, e.isDir) }
            }
            row.addView(label)
            row.addView(dlBtn)
            transferDirList.addView(row)
        }
    }

    private fun buildVirtualMouseWidget() {
        virtualMouseBox = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = roundedBg("#DD111827", 14f)
            setPadding(14, 12, 14, 12)
            visibility = View.GONE
        }

        // Top row: 指针放大 + 拖文件(锁定左键)
        val topRow = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL }
        lateinit var btnZoomPtr: Button
        btnZoomPtr = Button(this).apply {
            text = "🔍 放大"
            textSize = 11f
            setTextColor(Color.WHITE)
            background = roundedBg("#1E293B", 8f)
            setPadding(10, 6, 10, 6)
            layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = 6 }
            setOnClickListener {
                if (zoomScale > 1.2f) {
                    resetZoom()
                    btnZoomPtr.text = "🔍 放大"
                } else {
                    zoomScale = 2.5f
                    val fw = remoteFrame.width.coerceAtLeast(1).toFloat()
                    val fh = remoteFrame.height.coerceAtLeast(1).toFloat()
                    val scale = minOf(fw / videoWidth.toFloat(), fh / videoHeight.toFloat())
                    val rw = videoWidth * scale
                    val rh = videoHeight * scale
                    val ux = (fw - rw) / 2f + cursorNormX.toFloat() * rw
                    val uy = (fh - rh) / 2f + cursorNormY.toFloat() * rh
                    val maxPanX = (fw * (zoomScale - 1f)) / 2f
                    val maxPanY = (fh * (zoomScale - 1f)) / 2f
                    panX = ((fw / 2f - ux) * zoomScale).coerceIn(-maxPanX, maxPanX)
                    panY = ((fh / 2f - uy) * zoomScale).coerceIn(-maxPanY, maxPanY)
                    surfaceView.scaleX = zoomScale
                    surfaceView.scaleY = zoomScale
                    surfaceView.translationX = panX
                    surfaceView.translationY = panY
                    btnZoomPtr.text = "🔍 1x"
                }
                updateCursorVisual()
            }
        }

        lateinit var btnDragFile: Button
        btnDragFile = Button(this).apply {
            text = "拖文件"
            textSize = 11f
            setTextColor(Color.WHITE)
            background = roundedBg("#1E293B", 8f)
            setPadding(10, 6, 10, 6)
            layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
            setOnClickListener {
                fileDragLocked = !fileDragLocked
                if (fileDragLocked) {
                    p2p.sendControl(JSONObject().put("action", "mouse_down").put("button", "left").put("x", cursorNormX).put("y", cursorNormY))
                    btnDragFile.text = "松开拖"
                    btnDragFile.background = roundedBg("#2563EB", 8f)
                } else {
                    p2p.sendControl(JSONObject().put("action", "mouse_up").put("button", "left").put("x", cursorNormX).put("y", cursorNormY))
                    btnDragFile.text = "拖文件"
                    btnDragFile.background = roundedBg("#1E293B", 8f)
                }
            }
        }
        topRow.addView(btnZoomPtr)
        topRow.addView(btnDragFile)
        virtualMouseBox.addView(topRow)

        // Middle row: 左键 | 右键
        val clickRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, 8, 0, 8)
        }
        clickRow.addView(Button(this).apply {
            text = "左键"
            textSize = 12f
            setTextColor(Color.WHITE)
            background = roundedBg("#334155", 8f)
            layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = 6 }
            setOnClickListener {
                p2p.sendControl(JSONObject().put("action", "mouse_click").put("button", "left").put("x", cursorNormX).put("y", cursorNormY))
            }
        })
        clickRow.addView(Button(this).apply {
            text = "右键"
            textSize = 12f
            setTextColor(Color.WHITE)
            background = roundedBg("#334155", 8f)
            layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
            setOnClickListener {
                p2p.sendControl(JSONObject().put("action", "mouse_click").put("button", "right").put("x", cursorNormX).put("y", cursorNormY))
            }
        })
        virtualMouseBox.addView(clickRow)

        // Bottom touch pad: drag here to move mouse cursor smoothly
        val dragPad = TextView(this).apply {
            text = "按住此处拖动鼠标位置"
            textSize = 11f
            gravity = Gravity.CENTER
            setTextColor(Color.parseColor("#CBD5E1"))
            background = roundedBg("#1E293B", 10f)
            setPadding(16, 26, 16, 26)
        }
        var padLastX = 0f
        var padLastY = 0f
        dragPad.setOnTouchListener { _, ev ->
            when (ev.actionMasked) {
                MotionEvent.ACTION_DOWN -> {
                    padLastX = ev.x
                    padLastY = ev.y
                }
                MotionEvent.ACTION_MOVE -> {
                    val dx = ev.x - padLastX
                    val dy = ev.y - padLastY
                    cursorNormX = (cursorNormX + dx / remoteFrame.width.coerceAtLeast(1) / zoomScale * 1.4).coerceIn(0.0, 1.0)
                    cursorNormY = (cursorNormY + dy / remoteFrame.height.coerceAtLeast(1) / zoomScale * 1.4).coerceIn(0.0, 1.0)
                    updateCursorVisual()
                    p2p.sendControl(JSONObject().put("action", "mouse_move").put("x", cursorNormX).put("y", cursorNormY))
                    padLastX = ev.x
                    padLastY = ev.y
                }
            }
            true
        }
        virtualMouseBox.addView(dragPad, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        val lp = FrameLayout.LayoutParams((190 * resources.displayMetrics.density).toInt(), ViewGroup.LayoutParams.WRAP_CONTENT, Gravity.BOTTOM or Gravity.START).apply {
            leftMargin = 24
            bottomMargin = 24
        }
        remoteFrame.addView(virtualMouseBox, lp)
    }

    private fun buildRightSidebar() {
        rightSidebar = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER_HORIZONTAL
            background = roundedBg("#CC111827", 14f)
            setPadding(10, 18, 10, 18)
        }

        fun sideItem(icon: String, label: String, onClick: () -> Unit): LinearLayout {
            return LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
                gravity = Gravity.CENTER
                setPadding(8, 14, 8, 14)
                addView(TextView(this@MainActivity).apply {
                    text = icon
                    textSize = 18f
                    gravity = Gravity.CENTER
                    setTextColor(Color.WHITE)
                })
                addView(TextView(this@MainActivity).apply {
                    text = label
                    textSize = 10f
                    gravity = Gravity.CENTER
                    setTextColor(Color.parseColor("#CBD5E1"))
                })
                setOnClickListener { onClick() }
            }
        }

        rightSidebar.addView(sideItem("☰", "操作") {
            keyboardDrawer.visibility = View.GONE
            hideSoftKeyboard()
            opsDrawer.visibility = if (opsDrawer.visibility == View.VISIBLE) View.GONE else View.VISIBLE
        })
        rightSidebar.addView(sideItem("⌨", "键盘") {
            opsDrawer.visibility = View.GONE
            if (keyboardDrawer.visibility == View.VISIBLE) {
                keyboardDrawer.visibility = View.GONE
                hideSoftKeyboard()
            } else {
                keyboardDrawer.visibility = View.VISIBLE
                showImeTab()
            }
        })
        rightSidebar.addView(sideItem("🖥", "显示桌面") {
            sendCombo("win", "d")
        })
        rightSidebar.addView(sideItem("⊞", "所有窗口") {
            sendCombo("win", "tab")
        })
        rightSidebar.addView(sideItem("📁", "传输") {
            opsDrawer.visibility = View.GONE
            keyboardDrawer.visibility = View.GONE
            hideSoftKeyboard()
            if (transferDrawer.visibility == View.VISIBLE) {
                transferDrawer.visibility = View.GONE
            } else {
                transferDrawer.visibility = View.VISIBLE
                p2p.requestListDir(transferPathInput.text.toString())
            }
        })
        rightSidebar.addView(sideItem("🎤", "语音键盘") {
            launchVoiceInput()
        })

        val lp = FrameLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.MATCH_PARENT, Gravity.END)
        remoteFrame.addView(rightSidebar, lp)
    }

    private fun buildOpsDrawer() {
        opsDrawer = ScrollView(this).apply {
            background = roundedBg("#EE1E293B", 16f)
            visibility = View.GONE
            setPadding(24, 24, 24, 24)
        }
        val box = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }

        val topRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER
        }
        fun quickBtn(text: String, bg: String = "#334155", onClick: () -> Unit): Button {
            return Button(this).apply {
                this.text = text
                textSize = 11f
                setTextColor(Color.WHITE)
                background = roundedBg(bg, 10f)
                setPadding(16, 12, 16, 12)
                setOnClickListener { onClick() }
                layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                    marginEnd = 10
                }
            }
        }
        topRow.addView(quickBtn("退出远控", "#DC2626") { exitRemoteView() })
        topRow.addView(quickBtn("旋转屏幕") {
            isLandscape = !isLandscape
            requestedOrientation = if (isLandscape) ActivityInfo.SCREEN_ORIENTATION_SENSOR_LANDSCAPE else ActivityInfo.SCREEN_ORIENTATION_PORTRAIT
        })
        lateinit var viewOnlyBtn: Button
        viewOnlyBtn = quickBtn("仅观看: 关") {
            viewOnly = !viewOnly
            viewOnlyBtn.text = if (viewOnly) "仅观看: 开" else "仅观看: 关"
            viewOnlyBtn.background = roundedBg(if (viewOnly) "#2563EB" else "#334155", 10f)
        }
        topRow.addView(viewOnlyBtn)
        topRow.addView(quickBtn("1x复位") { resetZoom() })
        box.addView(topRow)

        box.addView(TextView(this).apply {
            text = "操作模式"
            setTextColor(Color.parseColor("#94A3B8"))
            textSize = 12f
            setPadding(0, 24, 0, 10)
        })
        val modeRow = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL }
        lateinit var btnDirect: Button
        lateinit var btnPointer: Button
        btnDirect = quickBtn("屏幕触控（直触+单指滑动滚屏）", "#2563EB") {
            touchMode = "direct"
            cursorView.visibility = View.GONE
            btnDirect.background = roundedBg("#2563EB", 10f)
            btnPointer.background = roundedBg("#334155", 10f)
        }
        btnPointer = quickBtn("鼠标指针（触控板模式）", "#334155") {
            touchMode = "pointer"
            cursorView.visibility = View.VISIBLE
            updateCursorVisual()
            btnPointer.background = roundedBg("#2563EB", 10f)
            btnDirect.background = roundedBg("#334155", 10f)
        }
        modeRow.addView(btnDirect)
        modeRow.addView(btnPointer)
        box.addView(modeRow)

        lateinit var btnVmouse: Button
        btnVmouse = quickBtn("虚拟鼠标悬浮窗: 关", "#334155") {
            virtualMouseEnabled = !virtualMouseEnabled
            virtualMouseBox.visibility = if (virtualMouseEnabled) View.VISIBLE else View.GONE
            cursorView.visibility = if (virtualMouseEnabled || touchMode == "pointer") View.VISIBLE else View.GONE
            if (virtualMouseEnabled) updateCursorVisual()
            btnVmouse.text = if (virtualMouseEnabled) "虚拟鼠标悬浮窗: 开" else "虚拟鼠标悬浮窗: 关"
            btnVmouse.background = roundedBg(if (virtualMouseEnabled) "#2563EB" else "#334155", 10f)
            opsDrawer.visibility = View.GONE
        }
        btnVmouse.layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { topMargin = 10 }
        box.addView(btnVmouse)

        box.addView(TextView(this).apply {
            text = "画质与帧率"
            setTextColor(Color.parseColor("#94A3B8"))
            textSize = 12f
            setPadding(0, 24, 0, 10)
        })
        val qRow = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL }
        qRow.addView(quickBtn("原画 2K 60FPS", "#2563EB") {
            p2p.sendControl(JSONObject().put("type", "quality").put("width", 2560).put("height", 1440).put("fps", 60).put("bitrate", 22))
            opsDrawer.visibility = View.GONE
        })
        qRow.addView(quickBtn("1080P 60FPS") {
            p2p.sendControl(JSONObject().put("type", "quality").put("width", 1920).put("height", 1080).put("fps", 60).put("bitrate", 18))
            opsDrawer.visibility = View.GONE
        })
        qRow.addView(quickBtn("720P 60FPS") {
            p2p.sendControl(JSONObject().put("type", "quality").put("width", 1280).put("height", 720).put("fps", 60).put("bitrate", 8))
            opsDrawer.visibility = View.GONE
        })
        box.addView(qRow)

        opsDrawer.addView(box)
        val lp = FrameLayout.LayoutParams((resources.displayMetrics.widthPixels * 0.65).toInt().coerceAtLeast(600), ViewGroup.LayoutParams.MATCH_PARENT, Gravity.END).apply {
            rightMargin = 130
        }
        remoteFrame.addView(opsDrawer, lp)
    }

    private fun buildKeyboardDrawer() {
        keyboardDrawer = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = roundedBg("#F2111827", 14f)
            visibility = View.GONE
            setPadding(16, 12, 16, 12)
        }

        // Invisible 1px direct InputConnection view (no EditText box holding text!)
        imeDirectView = object : View(this) {
            override fun onCheckIsTextEditor(): Boolean = true
            override fun onCreateInputConnection(outAttrs: EditorInfo): android.view.inputmethod.InputConnection {
                outAttrs.inputType = android.text.InputType.TYPE_CLASS_TEXT
                outAttrs.imeOptions = EditorInfo.IME_ACTION_NONE or EditorInfo.IME_FLAG_NO_EXTRACT_UI or EditorInfo.IME_FLAG_NO_FULLSCREEN
                return object : android.view.inputmethod.BaseInputConnection(this, false) {
                    override fun commitText(text: CharSequence?, newCursorPosition: Int): Boolean {
                        val s = text?.toString() ?: ""
                        if (s.isNotEmpty()) {
                            p2p.sendControl(JSONObject().put("action", "type_text").put("text", s))
                        }
                        return true
                    }

                    override fun deleteSurroundingText(beforeLength: Int, afterLength: Int): Boolean {
                        repeat(beforeLength.coerceAtLeast(1)) {
                            sendKeyTap("backspace")
                        }
                        return true
                    }

                    override fun sendKeyEvent(event: KeyEvent): Boolean {
                        if (event.action == KeyEvent.ACTION_DOWN) {
                            when (event.keyCode) {
                                KeyEvent.KEYCODE_DEL -> sendKeyTap("backspace")
                                KeyEvent.KEYCODE_ENTER -> sendKeyTap("enter")
                                KeyEvent.KEYCODE_SPACE -> p2p.sendControl(JSONObject().put("action", "type_text").put("text", " "))
                                else -> {
                                    val u = event.unicodeChar
                                    if (u > 0) {
                                        p2p.sendControl(JSONObject().put("action", "type_text").put("text", String(Character.toChars(u))))
                                    }
                                }
                            }
                        }
                        return true
                    }
                }
            }
        }.apply {
            isFocusable = true
            isFocusableInTouchMode = true
        }
        keyboardDrawer.addView(imeDirectView, LinearLayout.LayoutParams(1, 1))

        val tabBar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, 8)
        }
        fun tabBtn(title: String, onClick: () -> Unit): TextView {
            return TextView(this).apply {
                text = title
                setTextColor(Color.WHITE)
                textSize = 14f
                gravity = Gravity.CENTER
                setPadding(24, 10, 24, 10)
                layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
                setOnClickListener { onClick() }
            }
        }
        tabIme = tabBtn("输入法") { showImeTab() }
        tabShortcuts = tabBtn("快捷键") { showShortcutsTab() }
        tabPcKb = tabBtn("电脑键盘") { showPcKeyboardTab() }
        tabBar.addView(tabIme)
        tabBar.addView(tabShortcuts)
        tabBar.addView(tabPcKb)
        tabBar.addView(TextView(this).apply {
            text = "✕"
            setTextColor(Color.parseColor("#CBD5E1"))
            textSize = 16f
            setPadding(24, 10, 24, 10)
            setOnClickListener {
                keyboardDrawer.visibility = View.GONE
                hideSoftKeyboard()
            }
        })
        keyboardDrawer.addView(tabBar)

        kbTabContent = FrameLayout(this)
        keyboardDrawer.addView(kbTabContent)

        val lp = FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT, Gravity.BOTTOM).apply {
            rightMargin = 130
        }
        remoteFrame.addView(keyboardDrawer, lp)

        // Keep keyboardDrawer floating right above the system soft keyboard even in immersive fullscreen
        ViewCompat.setOnApplyWindowInsetsListener(keyboardDrawer) { v, insets ->
            val imeBottom = insets.getInsets(WindowInsetsCompat.Type.ime()).bottom
            val params = v.layoutParams as FrameLayout.LayoutParams
            params.bottomMargin = imeBottom
            v.layoutParams = params
            insets
        }
    }

    private fun highlightKbTab(active: Int) {
        val tabs = listOf(tabIme, tabShortcuts, tabPcKb)
        tabs.forEachIndexed { idx, tv ->
            if (idx == active) {
                tv.setTextColor(Color.parseColor("#60A5FA"))
                tv.setTypeface(null, android.graphics.Typeface.BOLD)
            } else {
                tv.setTextColor(Color.parseColor("#CBD5E1"))
                tv.setTypeface(null, android.graphics.Typeface.NORMAL)
            }
        }
    }

    private fun showImeTab() {
        highlightKbTab(0)
        kbTabContent.removeAllViews()
        imeDirectView.requestFocus()
        val imm = getSystemService(Context.INPUT_METHOD_SERVICE) as InputMethodManager
        imm.showSoftInput(imeDirectView, InputMethodManager.SHOW_IMPLICIT)
    }

    private fun hideSoftKeyboard() {
        val imm = getSystemService(Context.INPUT_METHOD_SERVICE) as InputMethodManager
        imm.hideSoftInputFromWindow(imeDirectView.windowToken, 0)
    }

    private fun showShortcutsTab() {
        highlightKbTab(1)
        hideSoftKeyboard()
        kbTabContent.removeAllViews()
        val grid = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        val rows = listOf(
            listOf("Caps Lock" to listOf("capslock"), "Ctrl+C\n复制" to listOf("ctrl", "c"), "Ctrl+V\n粘贴" to listOf("ctrl", "v"), "Ctrl+X\n剪切" to listOf("ctrl", "x"), "Ctrl+A\n全选" to listOf("ctrl", "a")),
            listOf("Ctrl+Z\n撤销" to listOf("ctrl", "z"), "Ctrl+S\n保存" to listOf("ctrl", "s"), "Win\n开始" to listOf("win"), "Win+D\n显示桌面" to listOf("win", "d"), "Win+Tab\n切换窗口" to listOf("win", "tab"))
        )
        rows.forEach { row ->
            val r = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL }
            row.forEach { (label, keys) ->
                r.addView(Button(this).apply {
                    text = label
                    textSize = 11f
                    setTextColor(Color.WHITE)
                    background = roundedBg("#1E293B", 8f)
                    layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                        setMargins(6, 6, 6, 6)
                    }
                    setOnClickListener {
                        if (keys.size == 1) sendKeyTap(keys[0]) else sendCombo(*keys.toTypedArray())
                    }
                })
            }
            grid.addView(r)
        }
        kbTabContent.addView(grid)
    }

    private fun showPcKeyboardTab() {
        highlightKbTab(2)
        hideSoftKeyboard()
        kbTabContent.removeAllViews()
        val root = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }

        val modRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val cb = CheckBox(this).apply {
            text = "组合键模式"
            setTextColor(Color.WHITE)
            isChecked = comboMode
            setOnCheckedChangeListener { _, checked ->
                comboMode = checked
                if (!checked) activeMods.clear()
            }
        }
        modRow.addView(cb)
        listOf("Ctrl" to "ctrl", "Shift" to "shift", "Alt" to "alt", "Win" to "win", "Esc" to "escape", "Tab" to "tab").forEach { (label, key) ->
            lateinit var b: Button
            b = Button(this).apply {
                text = label
                textSize = 11f
                setTextColor(Color.WHITE)
                background = roundedBg(if (activeMods.contains(key)) "#2563EB" else "#1E293B", 6f)
                layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { setMargins(4, 4, 4, 4) }
                setOnClickListener {
                    if (comboMode && key in listOf("ctrl", "shift", "alt", "win")) {
                        if (activeMods.contains(key)) activeMods.remove(key) else activeMods.add(key)
                        b.background = roundedBg(if (activeMods.contains(key)) "#2563EB" else "#1E293B", 6f)
                    } else {
                        sendPcKey(key)
                    }
                }
            }
            modRow.addView(b)
        }
        root.addView(modRow)

        val keyRows = listOf(
            listOf("1","2","3","4","5","6","7","8","9","0"),
            listOf("Q","W","E","R","T","Y","U","I","O","P"),
            listOf("A","S","D","F","G","H","J","K","L","Backspace"),
            listOf("Z","X","C","V","B","N","M","Space","Enter")
        )
        keyRows.forEach { kr ->
            val r = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL }
            kr.forEach { k ->
                r.addView(Button(this).apply {
                    text = if (k == "Backspace") "⌫" else k
                    textSize = 11f
                    setTextColor(Color.WHITE)
                    background = roundedBg("#1E293B", 6f)
                    setPadding(4, 8, 4, 8)
                    val w = if (k == "Space" || k == "Enter") 1.5f else 1f
                    layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, w).apply { setMargins(3, 3, 3, 3) }
                    setOnClickListener { sendPcKey(k.lowercase()) }
                })
            }
            root.addView(r)
        }
        kbTabContent.addView(root)
    }

    private fun sendPcKey(key: String) {
        if (comboMode && activeMods.isNotEmpty()) {
            val all = activeMods.toList() + key
            sendCombo(*all.toTypedArray())
        } else {
            sendKeyTap(key)
        }
    }

    private fun sendKeyTap(key: String) {
        p2p.sendControl(JSONObject().put("action", "key_tap").put("key", key))
    }

    private fun sendCombo(vararg keys: String) {
        val arr = JSONArray()
        keys.forEach { arr.put(it) }
        p2p.sendControl(JSONObject().put("action", "key_combo").put("keys", arr))
    }

    private fun resetZoom() {
        zoomScale = 1f
        panX = 0f
        panY = 0f
        surfaceView.scaleX = 1f
        surfaceView.scaleY = 1f
        surfaceView.translationX = 0f
        surfaceView.translationY = 0f
    }

    private fun updateCursorVisual() {
        val fw = remoteFrame.width.coerceAtLeast(1).toFloat()
        val fh = remoteFrame.height.coerceAtLeast(1).toFloat()
        val scale = minOf(fw / videoWidth.toFloat(), fh / videoHeight.toFloat())
        val rw = videoWidth * scale
        val rh = videoHeight * scale
        val left = (fw - rw) / 2f
        val top = (fh - rh) / 2f
        val ux = (left + cursorNormX.toFloat() * rw)
        val uy = (top + cursorNormY.toFloat() * rh)
        val cx = fw / 2f
        val cy = fh / 2f
        cursorView.x = (ux - cx) * zoomScale + cx + panX - 14
        cursorView.y = (uy - cy) * zoomScale + cy + panY - 14
    }

    private fun screenToPcNorm(vx: Float, vy: Float): Pair<Double, Double> {
        val fw = remoteFrame.width.coerceAtLeast(1).toFloat()
        val fh = remoteFrame.height.coerceAtLeast(1).toFloat()
        val cx = fw / 2f
        val cy = fh / 2f
        val unscaledX = (vx - cx - panX) / zoomScale + cx
        val unscaledY = (vy - cy - panY) / zoomScale + cy

        val scale = minOf(fw / videoWidth.toFloat(), fh / videoHeight.toFloat())
        val rw = videoWidth * scale
        val rh = videoHeight * scale
        val left = (fw - rw) / 2f
        val top = (fh - rh) / 2f
        val nx = ((unscaledX - left) / rw).coerceIn(0f, 1f).toDouble()
        val ny = ((unscaledY - top) / rh).coerceIn(0f, 1f).toDouble()
        return nx to ny
    }

    private fun attachTouchController(view: View) {
        var downX = 0f
        var downY = 0f
        var lastX = 0f
        var lastY = 0f
        var moved = false
        var longPressed = false
        var lastTapTime = 0L
        var lastPinchSpan = 0f
        var lastMidX = 0f
        var lastMidY = 0f
        var multiTouchUsed = false

        val longPressRunnable = Runnable {
            if (!moved && !multiTouchUsed && !viewOnly) {
                longPressed = true
                if (touchMode == "direct") {
                    val (nx, ny) = screenToPcNorm(downX, downY)
                    p2p.sendControl(JSONObject().put("action", "mouse_click").put("button", "right").put("x", nx).put("y", ny))
                } else {
                    p2p.sendControl(JSONObject().put("action", "mouse_click").put("button", "right").put("x", cursorNormX).put("y", cursorNormY))
                }
                view.performHapticFeedback(HapticFeedbackConstants.LONG_PRESS)
            }
        }

        view.setOnTouchListener { _, ev ->
            if (viewOnly && ev.pointerCount == 1) {
                return@setOnTouchListener true
            }
            when (ev.actionMasked) {
                MotionEvent.ACTION_DOWN -> {
                    downX = ev.x; downY = ev.y
                    lastX = ev.x; lastY = ev.y
                    moved = false
                    longPressed = false
                    multiTouchUsed = false
                    mainHandler.postDelayed(longPressRunnable, 450)
                }

                MotionEvent.ACTION_POINTER_DOWN -> {
                    multiTouchUsed = true
                    mainHandler.removeCallbacks(longPressRunnable)
                    if (ev.pointerCount >= 2) {
                        lastPinchSpan = hypot((ev.getX(0) - ev.getX(1)).toDouble(), (ev.getY(0) - ev.getY(1)).toDouble()).toFloat()
                        lastMidX = (ev.getX(0) + ev.getX(1)) / 2f
                        lastMidY = (ev.getY(0) + ev.getY(1)) / 2f
                    }
                }

                MotionEvent.ACTION_MOVE -> {
                    if (ev.pointerCount >= 2) {
                        multiTouchUsed = true
                        val span = hypot((ev.getX(0) - ev.getX(1)).toDouble(), (ev.getY(0) - ev.getY(1)).toDouble()).toFloat()
                        val midX = (ev.getX(0) + ev.getX(1)) / 2f
                        val midY = (ev.getY(0) + ev.getY(1)) / 2f
                        if (lastPinchSpan > 10f) {
                            zoomScale = (zoomScale * (span / lastPinchSpan)).coerceIn(1f, 4f)
                        }
                        if (zoomScale > 1.02f) {
                            val maxPanX = (remoteFrame.width * (zoomScale - 1f)) / 2f
                            val maxPanY = (remoteFrame.height * (zoomScale - 1f)) / 2f
                            panX = (panX + (midX - lastMidX)).coerceIn(-maxPanX, maxPanX)
                            panY = (panY + (midY - lastMidY)).coerceIn(-maxPanY, maxPanY)
                        } else {
                            panX = 0f; panY = 0f
                        }
                        surfaceView.scaleX = zoomScale
                        surfaceView.scaleY = zoomScale
                        surfaceView.translationX = panX
                        surfaceView.translationY = panY
                        if (touchMode == "pointer") updateCursorVisual()
                        lastPinchSpan = span
                        lastMidX = midX
                        lastMidY = midY
                    } else if (!multiTouchUsed && !longPressed && !viewOnly) {
                        if (!moved && hypot((ev.x - downX).toDouble(), (ev.y - downY).toDouble()) > 12) {
                            moved = true
                            mainHandler.removeCallbacks(longPressRunnable)
                        }
                        if (moved) {
                            val dx = ev.x - lastX
                            val dy = ev.y - lastY
                            if (touchMode == "direct") {
                                if (zoomScale > 1.05f) {
                                    // When zoomed in, single-finger drag pans freely across the screen so user can tap anywhere
                                    val maxPanX = (remoteFrame.width * (zoomScale - 1f)) / 2f
                                    val maxPanY = (remoteFrame.height * (zoomScale - 1f)) / 2f
                                    panX = (panX + dx).coerceIn(-maxPanX, maxPanX)
                                    panY = (panY + dy).coerceIn(-maxPanY, maxPanY)
                                    surfaceView.translationX = panX
                                    surfaceView.translationY = panY
                                } else {
                                    val (nx, ny) = screenToPcNorm(downX, downY)
                                    p2p.sendControl(JSONObject().put("action", "mouse_move").put("x", nx).put("y", ny))
                                    p2p.sendControl(JSONObject().put("action", "mouse_wheel").put("delta", (dy * 3.5f).toInt()))
                                }
                            } else {
                                cursorNormX = (cursorNormX + dx / remoteFrame.width.coerceAtLeast(1) / zoomScale).coerceIn(0.0, 1.0)
                                cursorNormY = (cursorNormY + dy / remoteFrame.height.coerceAtLeast(1) / zoomScale).coerceIn(0.0, 1.0)
                                updateCursorVisual()
                                p2p.sendControl(JSONObject().put("action", "mouse_move").put("x", cursorNormX).put("y", cursorNormY))
                            }
                        }
                        lastX = ev.x
                        lastY = ev.y
                    }
                }

                MotionEvent.ACTION_UP -> {
                    mainHandler.removeCallbacks(longPressRunnable)
                    if (!viewOnly && !multiTouchUsed && !longPressed && !moved) {
                        val now = System.currentTimeMillis()
                        val (nx, ny) = if (touchMode == "direct") screenToPcNorm(ev.x, ev.y) else (cursorNormX to cursorNormY)
                        if (now - lastTapTime < 280) {
                            p2p.sendControl(JSONObject().put("action", "mouse_dblclick").put("button", "left").put("x", nx).put("y", ny))
                            lastTapTime = 0L
                        } else {
                            p2p.sendControl(JSONObject().put("action", "mouse_click").put("button", "left").put("x", nx).put("y", ny))
                            lastTapTime = now
                        }
                    }
                }

                MotionEvent.ACTION_CANCEL -> {
                    mainHandler.removeCallbacks(longPressRunnable)
                }
            }
            true
        }
    }

    private fun buildRegisterView() {
        val outer = FrameLayout(this).apply {
            setBackgroundColor(Color.parseColor("#F5F7FB"))
        }
        val layout = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER_HORIZONTAL
            setPadding(64, 140, 64, 64)
        }
        val title = TextView(this).apply {
            text = "注册新账号"
            textSize = 26f
            setTypeface(null, android.graphics.Typeface.BOLD)
            setTextColor(Color.parseColor("#0F172A"))
            setPadding(0, 0, 0, 48)
        }
        val regUser = EditText(this).apply {
            hint = "请输入用户名（至少2位）"
            setTextColor(Color.parseColor("#0F172A"))
            setHintTextColor(Color.parseColor("#94A3B8"))
            background = roundedBg("#FFFFFF", 14f)
            setPadding(40, 32, 40, 32)
            textSize = 16f
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { bottomMargin = 20 }
        }
        val regPass1 = EditText(this).apply {
            hint = "请输入密码（至少4位）"
            inputType = android.text.InputType.TYPE_CLASS_TEXT or android.text.InputType.TYPE_TEXT_VARIATION_PASSWORD
            setTextColor(Color.parseColor("#0F172A"))
            setHintTextColor(Color.parseColor("#94A3B8"))
            background = roundedBg("#FFFFFF", 14f)
            setPadding(40, 32, 40, 32)
            textSize = 16f
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { bottomMargin = 20 }
        }
        val regPass2 = EditText(this).apply {
            hint = "请再次输入密码确认"
            inputType = android.text.InputType.TYPE_CLASS_TEXT or android.text.InputType.TYPE_TEXT_VARIATION_PASSWORD
            setTextColor(Color.parseColor("#0F172A"))
            setHintTextColor(Color.parseColor("#94A3B8"))
            background = roundedBg("#FFFFFF", 14f)
            setPadding(40, 32, 40, 32)
            textSize = 16f
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { bottomMargin = 36 }
        }
        val btnSubmit = Button(this).apply {
            text = "立即注册"
            textSize = 16f
            setTextColor(Color.WHITE)
            background = roundedBg("#2563EB", 14f)
            setPadding(0, 28, 0, 28)
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { bottomMargin = 20 }
            setOnClickListener {
                val u = regUser.text.toString().trim()
                val p1 = regPass1.text.toString()
                val p2 = regPass2.text.toString()
                if (u.length < 2 || p1.length < 4) {
                    AlertDialog.Builder(this@MainActivity).setTitle("输入有误").setMessage("用户名至少2位，密码至少4位").setPositiveButton("确定", null).show()
                    return@setOnClickListener
                }
                if (p1 != p2) {
                    AlertDialog.Builder(this@MainActivity).setTitle("密码不一致").setMessage("两次输入的密码不一致，请重新输入").setPositiveButton("确定", null).show()
                    return@setOnClickListener
                }
                pendingRegisterNotice = true
                userInput.setText(u)
                passInput.setText(p1)
                signaling.connect(serverUrlValue, u, p1, true)
            }
        }
        val btnBack = Button(this).apply {
            text = "返回登录"
            textSize = 15f
            setTextColor(Color.parseColor("#64748B"))
            background = roundedBg("#E2E8F0", 14f)
            setPadding(0, 24, 0, 24)
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
            setOnClickListener { rootFlipper.displayedChild = 0 }
        }
        layout.addView(title)
        layout.addView(regUser)
        layout.addView(regPass1)
        layout.addView(regPass2)
        layout.addView(btnSubmit)
        layout.addView(btnBack)
        outer.addView(layout)
        rootFlipper.addView(outer)
    }

    private fun renderDevices(devices: List<DeviceInfo>) {
        // Persist successful login credentials & enable auto-login
        val u = userInput.text.toString().trim()
        val p = passInput.text.toString()
        if (u.isNotEmpty() && p.isNotEmpty()) {
            getSharedPreferences("yuancheng_v1", Context.MODE_PRIVATE).edit()
                .putString("saved_user", u)
                .putString("saved_pass", p)
                .putBoolean("auto_login", true)
                .apply()
        }
        if (rootFlipper.displayedChild == 0 || rootFlipper.displayedChild == 3) {
            rootFlipper.displayedChild = 1
        }
        if (pendingRegisterNotice) {
            pendingRegisterNotice = false
            AlertDialog.Builder(this)
                .setTitle("注册成功")
                .setMessage("账号 ${userInput.text} 注册成功，已自动登录！")
                .setPositiveButton("确定", null)
                .show()
        }
        deviceContainer.removeAllViews()
        val others = devices.filter { it.deviceId != signaling.deviceId }
        val onlineList = others.filter { it.online }
        val offlineList = others.filter { !it.online }

        fun addSection(title: String, items: List<DeviceInfo>, isOnline: Boolean) {
            deviceContainer.addView(TextView(this).apply {
                text = "$title ${items.size}"
                textSize = 13f
                setTextColor(Color.parseColor("#64748B"))
                setPadding(8, 16, 8, 14)
            })
            items.forEach { d ->
                val card = LinearLayout(this).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    background = roundedBg("#FFFFFF", 14f)
                    setPadding(16, 16, 28, 16)
                    alpha = if (isOnline) 1f else 0.6f
                    setOnClickListener {
                        if (isOnline) enterRemoteView(d.deviceId)
                    }
                }
                val thumb = TextView(this).apply {
                    text = if (isOnline) "● 在线" else "○ 离线"
                    textSize = 11f
                    setTextColor(Color.WHITE)
                    gravity = Gravity.TOP or Gravity.START
                    setPadding(16, 12, 16, 12)
                    background = roundedBg(if (isOnline) "#2563EB" else "#94A3B8", 10f)
                    layoutParams = LinearLayout.LayoutParams(240, 140).apply { marginEnd = 28 }
                }
                val infoCol = LinearLayout(this).apply {
                    orientation = LinearLayout.VERTICAL
                    layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
                }
                infoCol.addView(TextView(this).apply {
                    text = d.deviceName
                    textSize = 16f
                    setTypeface(null, android.graphics.Typeface.BOLD)
                    setTextColor(Color.parseColor("#0F172A"))
                })
                infoCol.addView(TextView(this).apply {
                    text = "${if (d.deviceType == "android") "📱" else "⊞"} ${d.os} · ${d.networkType}"
                    textSize = 12f
                    setTextColor(Color.parseColor("#64748B"))
                    setPadding(0, 8, 0, 0)
                })
                val arrow = TextView(this).apply {
                    text = "›"
                    textSize = 22f
                    setTextColor(Color.parseColor("#94A3B8"))
                }
                card.addView(thumb)
                card.addView(infoCol)
                card.addView(arrow)

                val lp = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = 18
                }
                deviceContainer.addView(card, lp)
            }
        }

        addSection("在线设备", onlineList, true)
        if (offlineList.isNotEmpty()) {
            addSection("离线设备", offlineList, false)
        }
    }

    private fun setImmersiveFullscreen(enable: Boolean) {
        WindowCompat.setDecorFitsSystemWindows(window, !enable)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
            window.attributes = window.attributes.apply {
                layoutInDisplayCutoutMode = if (enable) {
                    WindowManager.LayoutParams.LAYOUT_IN_DISPLAY_CUTOUT_MODE_SHORT_EDGES
                } else {
                    WindowManager.LayoutParams.LAYOUT_IN_DISPLAY_CUTOUT_MODE_DEFAULT
                }
            }
        }
        val controller = WindowInsetsControllerCompat(window, window.decorView)
        if (enable) {
            controller.systemBarsBehavior = WindowInsetsControllerCompat.BEHAVIOR_SHOW_TRANSIENT_BARS_BY_SWIPE
            controller.hide(WindowInsetsCompat.Type.systemBars())
        } else {
            controller.show(WindowInsetsCompat.Type.systemBars())
        }
    }

    override fun onWindowFocusChanged(hasFocus: Boolean) {
        super.onWindowFocusChanged(hasFocus)
        if (hasFocus && ::rootFlipper.isInitialized && rootFlipper.displayedChild == 2) {
            setImmersiveFullscreen(true)
        }
    }

    private fun enterRemoteView(targetId: String) {
        activeTargetId = targetId
        p2pRetryCount = 0
        isLandscape = true
        requestedOrientation = ActivityInfo.SCREEN_ORIENTATION_SENSOR_LANDSCAPE
        setImmersiveFullscreen(true)
        rootFlipper.displayedChild = 2
        p2p.connectTo(targetId)
        val r = object : Runnable {
            override fun run() {
                p2p.queryStats()
                mainHandler.postDelayed(this, 1000)
            }
        }
        statsTimer = r
        mainHandler.postDelayed(r, 1000)
    }

    private fun exitRemoteView() {
        activeTargetId = null
        statsTimer?.let { mainHandler.removeCallbacks(it) }
        statsTimer = null
        opsDrawer.visibility = View.GONE
        keyboardDrawer.visibility = View.GONE
        transferDrawer.visibility = View.GONE
        virtualMouseBox.visibility = View.GONE
        virtualMouseEnabled = false
        fileDragLocked = false
        cursorView.visibility = View.GONE
        hideSoftKeyboard()
        resetZoom()
        p2p.disconnect()
        surfaceView.clearImage()
        setImmersiveFullscreen(false)
        requestedOrientation = ActivityInfo.SCREEN_ORIENTATION_UNSPECIFIED
        rootFlipper.displayedChild = 1
    }

    private fun updateState(state: ConnectionState, code: FailureCode?, detail: String) {
        val now = System.currentTimeMillis()
        stateHistory.lastOrNull()?.let { if (it.exitedAtMs == null) it.exitedAtMs = now }
        stateHistory.add(StateEvent(state, now, null, code, detail))
        mainHandler.post {
            stateText.text = state.name
            if (::hudText.isInitialized && rootFlipper.displayedChild == 2 && state != ConnectionState.STREAMING) {
                hudText.text = "${state.name}: $detail"
            }
            if (state == ConnectionState.P2P_CONNECTED || state == ConnectionState.STREAMING) {
                p2pRetryCount = 0
            }
            if (state == ConnectionState.ONLINE && activeTargetId != null && rootFlipper.displayedChild == 2) {
                // Network switched (e.g. Wi-Fi <-> 5G) and signaling reconnected; auto-recover P2P
                p2pRetryCount = 0
                p2p.connectTo(activeTargetId!!)
            }
            if (state == ConnectionState.FAILED && code != null) {
                val wasRegister = pendingRegisterNotice
                pendingRegisterNotice = false
                val page = rootFlipper.displayedChild
                if (page == 2 && code == FailureCode.ICE_CHECK_FAILED && activeTargetId != null && p2pRetryCount < 2) {
                    p2pRetryCount++
                    hudText.text = "UDP 打洞未通，正在换端口第 ${p2pRetryCount + 1}/3 次重试..."
                    mainHandler.postDelayed({
                        val tid = activeTargetId
                        if (tid != null && rootFlipper.displayedChild == 2) {
                            p2p.connectTo(tid)
                        }
                    }, 800)
                    return@post
                }
                if (page == 3 || wasRegister) {
                    AlertDialog.Builder(this)
                        .setTitle("注册失败")
                        .setMessage(detail.ifEmpty { "注册失败，请稍后重试。" })
                        .setPositiveButton("确定", null)
                        .show()
                } else if (page == 0) {
                    AlertDialog.Builder(this)
                        .setTitle("登录失败")
                        .setMessage(detail.ifEmpty { "用户名或密码错误，请检查后重试。" })
                        .setPositiveButton("确定", null)
                        .show()
                } else {
                    showFailureDialog(code, detail)
                }
            }
        }
    }

    private fun showFailureDialog(code: FailureCode, detail: String) {
        AlertDialog.Builder(this)
            .setTitle("连接失败（${code.label}）")
            .setMessage("原因：$detail\n\n建议：${code.suggestion}")
            .setPositiveButton("确定", null)
            .show()
    }

    private fun launchVoiceInput() {
        if (ContextCompat.checkSelfPermission(this, Manifest.permission.RECORD_AUDIO) == PackageManager.PERMISSION_GRANTED) {
            showOfflineVoiceDialog()
        } else {
            micPermLauncher.launch(Manifest.permission.RECORD_AUDIO)
        }
    }

    private fun showOfflineVoiceDialog() {
        val wrap = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(48, 32, 48, 16)
        }
        val statusTv = TextView(this).apply {
            text = "正在初始化语音识别..."
            textSize = 13f
            setTextColor(Color.parseColor("#38BDF8"))
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = 20
            }
        }
        val resultEt = EditText(this).apply {
            hint = "识别出的文字将显示在这里，支持实时修改..."
            minLines = 3
            textSize = 15f
        }
        wrap.addView(statusTv)
        wrap.addView(resultEt)

        val finalBuf = StringBuilder()
        val dlg = AlertDialog.Builder(this)
            .setTitle("🎤 离线语音键盘")
            .setView(wrap)
            .setPositiveButton("发送输入") { _, _ ->
                voiceHelper.stop()
                val text = resultEt.text.toString().trim()
                if (text.isNotEmpty()) {
                    p2p.sendControl(JSONObject().put("action", "type_text").put("text", text))
                    Toast.makeText(this, "已输入：$text", Toast.LENGTH_SHORT).show()
                }
            }
            .setNeutralButton("清空", null)
            .setNegativeButton("取消") { _, _ -> voiceHelper.stop() }
            .setOnDismissListener { voiceHelper.stop() }
            .create()

        dlg.show()
        dlg.getButton(AlertDialog.BUTTON_NEUTRAL)?.setOnClickListener {
            finalBuf.clear()
            resultEt.setText("")
        }

        voiceHelper.start(
            onStatus = { st -> statusTv.text = st },
            onPartial = { p ->
                val combined = (finalBuf.toString() + p).trim()
                resultEt.setText(combined)
                resultEt.setSelection(combined.length)
            },
            onFinal = { f ->
                finalBuf.append(f)
                val combined = finalBuf.toString().trim()
                resultEt.setText(combined)
                resultEt.setSelection(combined.length)
            },
            onError = { err ->
                statusTv.text = err
                statusTv.setTextColor(Color.parseColor("#EF4444"))
            }
        )
    }

    private fun updateHostPermStatus() {
        val capOk = if (::p2p.isInitialized && p2p.hasMediaProjectionPermission()) "已开启 ✓" else "未开启"
        val accOk = if (RemoteAccessibilityService.instance != null) "已开启 ✓" else "未开启"
        hostPermStatusText?.text = "屏幕共享：$capOk   ·   远程触控(无障碍)：$accOk"
    }

    override fun onResume() {
        super.onResume()
        updateHostPermStatus()
    }

    override fun onDestroy() {
        super.onDestroy()
        voiceHelper.stop()
        p2p.disconnect()
        signaling.close()
        surfaceView.release()
        eglBase.release()
    }
}
