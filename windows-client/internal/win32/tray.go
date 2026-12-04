//go:build windows

package win32

import (
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"
)

var (
	shell32                  = syscall.NewLazyDLL("shell32.dll")
	procShellNotifyIconW     = shell32.NewProc("Shell_NotifyIconW")
	procCreateWindowExW      = user32.NewProc("CreateWindowExW")
	procDefWindowProcW       = user32.NewProc("DefWindowProcW")
	procRegisterClassExW     = user32.NewProc("RegisterClassExW")
	procGetMessageW          = user32.NewProc("GetMessageW")
	procTranslateMessage     = user32.NewProc("TranslateMessage")
	procDispatchMessageW     = user32.NewProc("DispatchMessageW")
	procPostQuitMessage      = user32.NewProc("PostQuitMessage")
	procCreatePopupMenu      = user32.NewProc("CreatePopupMenu")
	procAppendMenuW          = user32.NewProc("AppendMenuW")
	procTrackPopupMenu       = user32.NewProc("TrackPopupMenu")
	procDestroyMenu          = user32.NewProc("DestroyMenu")
	procSetForegroundWindow  = user32.NewProc("SetForegroundWindow")
	procGetCursorPos         = user32.NewProc("GetCursorPos")
	procLoadImageW           = user32.NewProc("LoadImageW")
	procDestroyIcon          = user32.NewProc("DestroyIcon")
	procGetModuleHandleW     = kernel32.NewProc("GetModuleHandleW")
)

const (
	wmDestroy      = 0x0002
	wmCommand      = 0x0111
	wmLButtonUp    = 0x0202
	wmLButtonDbl   = 0x0203
	wmRButtonUp    = 0x0205
	wmTrayCallback = 0x8000 + 1

	nimAdd    = 0x00000000
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004

	mfString    = 0x00000000
	mfChecked   = 0x00000008
	mfUnchecked = 0x00000000
	mfSeparator = 0x00000800

	tpmRightButton = 0x0002
	tpmReturnCmd   = 0x0100

	imageIcon       = 1
	lrLoadFromFile  = 0x00000010
	lrDefaultSize   = 0x00000040

	menuOpenUI    = 1001
	menuAutoStart = 1002
	menuExit      = 1003
)

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type notifyIconDataW struct {
	cbSize           uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            uintptr
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         [16]byte
	hBalloonIcon     uintptr
}

type point struct {
	X, Y int32
}

type msg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
}

// StartTray starts the Windows system tray icon on a dedicated OS thread.
// Right-clicking opens a menu with "打开主界面", "开机自启动", and "退出程序".
func StartTray(tooltip string, iconBytes []byte, onOpenUI func(), onToggleAutoStart func() bool, isAutoStart func() bool, onExit func()) {
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hInst, _, _ := procGetModuleHandleW.Call(0)
		className, _ := syscall.UTF16PtrFromString("YuanChengV1TrayClass")

		var hIcon uintptr
		if len(iconBytes) > 0 {
			icoPath := filepath.Join(os.TempDir(), "yuancheng-v1-tray.ico")
			if err := os.WriteFile(icoPath, iconBytes, 0600); err == nil {
				p, _ := syscall.UTF16PtrFromString(icoPath)
				hIcon, _, _ = procLoadImageW.Call(0, uintptr(unsafe.Pointer(p)), imageIcon, 0, 0, lrLoadFromFile|lrDefaultSize)
			}
		}

		var hwnd uintptr
		var nid notifyIconDataW

		showMenu := func() {
			hMenu, _, _ := procCreatePopupMenu.Call()
			if hMenu == 0 {
				return
			}
			defer procDestroyMenu.Call(hMenu)

			openText, _ := syscall.UTF16PtrFromString("打开主界面")
			_, _, _ = procAppendMenuW.Call(hMenu, mfString, menuOpenUI, uintptr(unsafe.Pointer(openText)))

			autoFlags := uintptr(mfString)
			if isAutoStart != nil && isAutoStart() {
				autoFlags |= mfChecked
			} else {
				autoFlags |= mfUnchecked
			}
			autoText, _ := syscall.UTF16PtrFromString("开机自启动")
			_, _, _ = procAppendMenuW.Call(hMenu, autoFlags, menuAutoStart, uintptr(unsafe.Pointer(autoText)))

			_, _, _ = procAppendMenuW.Call(hMenu, mfSeparator, 0, 0)

			exitText, _ := syscall.UTF16PtrFromString("退出程序")
			_, _, _ = procAppendMenuW.Call(hMenu, mfString, menuExit, uintptr(unsafe.Pointer(exitText)))

			var pt point
			_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
			_, _, _ = procSetForegroundWindow.Call(hwnd)
			cmd, _, _ := procTrackPopupMenu.Call(hMenu, tpmRightButton|tpmReturnCmd, uintptr(pt.X), uintptr(pt.Y), 0, hwnd, 0)
			switch cmd {
			case menuOpenUI:
				if onOpenUI != nil {
					go onOpenUI()
				}
			case menuAutoStart:
				if onToggleAutoStart != nil {
					onToggleAutoStart()
				}
			case menuExit:
				_, _, _ = procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
				if hIcon != 0 {
					_, _, _ = procDestroyIcon.Call(hIcon)
				}
				_, _, _ = procPostQuitMessage.Call(0)
				if onExit != nil {
					go onExit()
				}
			}
		}

		wndProc := syscall.NewCallback(func(h, message, wParam, lParam uintptr) uintptr {
			switch message {
			case wmTrayCallback:
				switch lParam {
				case wmLButtonUp, wmLButtonDbl:
					if onOpenUI != nil {
						go onOpenUI()
					}
				case wmRButtonUp:
					showMenu()
				}
				return 0
			case wmDestroy:
				_, _, _ = procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
				_, _, _ = procPostQuitMessage.Call(0)
				return 0
			}
			r, _, _ := procDefWindowProcW.Call(h, message, wParam, lParam)
			return r
		})

		wc := wndClassExW{
			cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			lpfnWndProc:   wndProc,
			hInstance:     hInst,
			lpszClassName: className,
		}
		_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

		winTitle, _ := syscall.UTF16PtrFromString("YuanChengV1Tray")
		hwnd, _, _ = procCreateWindowExW.Call(
			0,
			uintptr(unsafe.Pointer(className)),
			uintptr(unsafe.Pointer(winTitle)),
			0, 0, 0, 0, 0,
			0, 0, hInst, 0,
		)
		if hwnd == 0 {
			return
		}

		nid = notifyIconDataW{
			cbSize:           uint32(unsafe.Sizeof(notifyIconDataW{})),
			hWnd:             hwnd,
			uID:              1,
			uFlags:           nifMessage | nifIcon | nifTip,
			uCallbackMessage: wmTrayCallback,
			hIcon:            hIcon,
		}
		tipUTF16, _ := syscall.UTF16FromString(tooltip)
		copy(nid.szTip[:], tipUTF16)
		_, _, _ = procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))

		var m msg
		for {
			ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(ret) <= 0 {
				break
			}
			_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
	}()
}
