# YuanCheng V1（纯 P2P 跨平台远程控制）

一个轻量级、**严格零 TURN / 零服务器媒体中继** 的纯 WebRTC P2P 跨平台远程桌面与手机控制工具。  
所有视频画面、鼠标键盘触控指令、文件传输流量均在设备之间通过 **STUN UDP 打洞直连**，信令服务器仅负责账号鉴权、在线设备列表与 SDP / ICE 候选交换。

> [!WARNING]
> **测试服务器重要说明**  
> 本项目默认配置了作者的个人测试服务器（信令：`http://8.130.208.84:8443`，STUN：`stun:8.130.208.84:3478`），仅用于临时体验与功能测试。  
> **该测试服务器到期后如果不再续费，将会失效并导致默认客户端无法登录或打洞。**  
> 如需长期稳定使用，强烈建议按本文下方的 **[自建部署教程](#自建部署与源码编译教程)** 部署自己的服务端。

---

## 核心功能

### 1. 四端互通控制
- **电脑控电脑（Windows ↔ Windows）**：最高支持原生 **2560×1440 @ 60FPS** H.264 画面（支持 NVENC / QSV / AMF 硬编自动探测与 `libx264` 软编回退），3 档自适应码率（ABR）。
- **手机控电脑（Android → Windows）**：横屏全屏触控（单击、双击、右击、长按拖拽、双指缩放、滚轮滑动）、虚拟键盘、常用快捷键（`Win+D` 显示桌面、`Win+Tab` 所有窗口、`Alt+Tab`、`Ctrl+C/V` 等）。
- **电脑控手机 / 手机控手机（Windows / Android → Android）**：Android 端支持通过 `MediaProjection` 共享本机屏幕，并通过无障碍服务（`RemoteAccessibilityService`）执行远程点击、滑动、返回、回到桌面、最近任务及文本输入。

### 2. 纯 P2P 文件与文件夹直传（免压缩）
- 基于 WebRTC `file-transfer` DataChannel 端到端直传，**不经过服务端中继**。
- 支持 **文件夹免压缩递归直传**（保持原有目录结构）与单文件/多文件传输，带实时进度提示。

### 3. Android 内置离线中文语音键盘
- 右侧悬浮栏 **「🎤 语音键盘」** 内置 **Vosk 离线中文语音识别引擎**，无需依赖手机系统自带语音服务（无 Google 服务也可使用）。
- 语音实时转写后支持手动微调，一键发送到远端光标输入框。

### 4. 多用户隔离与账号系统
- 支持 **注册新账号**（二次密码确认）与 **账号登录**，自动保存登录态，支持退出登录与切换账号。
- 严格按用户名隔离设备列表，仅可查看并控制自己账号下的在线设备。

### 5. Windows 单文件便携与系统托盘
- **单文件独立运行**（内置压缩 `ffmpeg` 与 Web UI，无需 `.bat` 启动脚本）。
- 默认注册 **开机自启动**（开机静默启动驻留右下角托盘）。
- 点击窗口右上角 `X` 仅关闭前端界面并最小化到托盘；**左键/双击托盘图标**可随时呼出界面，**右键托盘 →「退出程序」**可彻底退出并清理残留子进程。

---

## 网络架构说明（重要）

```text
[被控端] <==== WebSocket 信令 (8443/tcp) ====> [信令服务器] <==== WebSocket ====> [控制端]
                                                   |
                                            内置 UDP STUN (3478/udp)
                                                   |
[被控端] <========== WebRTC P2P 直连 (H.264 视频 + 控制 + 文件 DataChannel) ==========> [控制端]
```

- **关于跨网穿透**：由于项目刻意禁用 TURN 中继（零带宽中转成本），在 **同一局域网 / 同一 Wi-Fi** 或 **至少一端为锥形 NAT（非对称型 NAT）** 的情况下可直接 P2P 连通；若两端同时处于严格的 **对称型 NAT（如部分 4G/5G 蜂窝网络或公司严格防火墙）**，纯 STUN 打洞可能会出现 `0FPS` 或连接失败，这是无 TURN 架构的物理限制。

---

## 快速使用教程

### 一、直接使用（Releases 预编译包）
1. 前往本仓库 **Releases** 下载：
   - Windows 客户端：`YuanCheng.exe`
   - Android 客户端：`yuancheng-v1-debug.apk`
2. 在两台或多台设备上分别打开客户端，**注册并登录同一个账号**。
3. 在设备列表中点击在线的另一台设备，即可发起远控。

### 二、Android 手机作为「被控端」的权限开启步骤
如果你想用 **电脑控手机** 或 **另一台手机控这台手机**：
1. 在被控手机上打开 App 并登录账号，切换到右下角 **「我的」** 页面。
2. 点击 **「开启被控屏幕共享」** 并允许系统录屏权限。
3. 点击 **「开启远程触控权限（无障碍）」**，在系统设置中开启 **YuanCheng V1 远程触控**。
4. 完成后即可从电脑端或其他手机点击该设备进行远程画面查看与触控操作。

---

## 自建部署与源码编译教程

### 目录结构
```text
.
├── signaling-server/   # Go 信令 + 内置 UDP STUN 服务器 + SQLite 存储
├── windows-client/     # Go Windows 客户端（含前端 UI、FFmpeg 采集、Win32 输入与系统托盘）
├── android-client/     # Kotlin Android 客户端（WebRTC、MediaProjection、无障碍、Vosk 离线语音）
├── shared/             # Go 公共信令与状态定义
└── p2p-probe/          # P2P / STUN 连通性探测工具
```

---

### 1. 部署信令与 STUN 服务器（Linux / Windows）

准备一台具有公网 IP 的云服务器，在安全组/防火墙中放行：
- **TCP `8443`**（HTTP API 与 WebSocket 信令）
- **UDP `3478`**（内置 STUN 服务）

编译并启动（以 Linux amd64 为例）：
```bash
cd signaling-server
GOOS=linux GOARCH=amd64 go build -o signaling-server-linux-amd64 .
```

上传到服务器后运行：
```bash
chmod +x signaling-server-linux-amd64
nohup ./signaling-server-linux-amd64 \
  -http :8443 \
  -stun :3478 \
  -stun-public stun:<你的服务器公网IP>:3478 > server.log 2>&1 &
```

---

### 2. 编译 Windows 单文件客户端

环境要求：Go 1.21+（Windows），以及一个 Windows 静态版 `ffmpeg.exe`。

1. 准备 `ffmpeg.exe` 并 gzip 压缩到 `windows-client/internal/capture/ffmpeg.exe.gz`：
   ```powershell
   # 示例：使用 Python 将 ffmpeg.exe 压缩为 ffmpeg.exe.gz
   python -c "import gzip,shutil; f=open('ffmpeg.exe','rb'); g=gzip.open('windows-client/internal/capture/ffmpeg.exe.gz','wb'); shutil.copyfileobj(f,g)"
   ```
2. （可选）修改默认信令地址：编辑 `windows-client/main.go` 中的 `-server` 默认值为你自己的服务器地址 `http://<你的IP>:8443`。
3. 编译单文件无黑框 EXE（自动嵌入 `app.ico` 图标）：
   ```powershell
   cd windows-client
   go build -ldflags "-s -w -H=windowsgui" -o YuanCheng.exe .
   ```

---

### 3. 编译 Android 客户端 APK

环境要求：Android Studio / JDK 17 / Android SDK（`compileSdk 34`）。

1. 下载 Vosk 离线中文小模型 [`vosk-model-small-cn-0.22.zip`](https://alphacephei.com/vosk/models/vosk-model-small-cn-0.22.zip)，解压后将其内容放入：
   ```text
   android-client/app/src/main/assets/model-cn/
   ```
   确保该目录下包含 `am/`、`conf/`、`graph/`、`ivector/` 以及 `uuid` 文件（内容为 `vosk-model-small-cn-0.22`）。
2. （可选）修改默认服务器地址：编辑 `android-client/app/src/main/java/com/yuancheng/v1/MainActivity.kt` 中的 `serverUrlValue`。
3. 编译 Debug APK：
   ```powershell
   cd android-client
   ./gradlew assembleDebug
   # 输出路径：android-client/app/build/outputs/apk/debug/app-debug.apk
   ```

---

## 开源协议

本项目基于 [GNU GPL-3.0 License](LICENSE) 开源（任何基于本项目的二次开发与分发必须同样保持开源）。
