//go:build windows

package win32

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"unsafe"
)

var (
	user32               = syscall.NewLazyDLL("user32.dll")
	kernel32             = syscall.NewLazyDLL("kernel32.dll")
	procSetDPIAware      = user32.NewProc("SetProcessDPIAware")
	procGetSystemMetrics = user32.NewProc("GetSystemMetrics")
	procSendInput        = user32.NewProc("SendInput")
	procVkKeyScanW       = user32.NewProc("VkKeyScanW")
	procMessageBoxW      = user32.NewProc("MessageBoxW")
	procCreateMutexW     = kernel32.NewProc("CreateMutexW")
)

const errorAlreadyExists = 183

// AcquireSingleInstance returns true if this is the first running instance on this machine.
func AcquireSingleInstance(name string) bool {
	ptr, _ := syscall.UTF16PtrFromString(name)
	h, _, err := procCreateMutexW.Call(0, 1, uintptr(unsafe.Pointer(ptr)))
	if h == 0 {
		return true
	}
	if errno, ok := err.(syscall.Errno); ok && errno == errorAlreadyExists {
		return false
	}
	return true
}

func init() {
	_, _, _ = procSetDPIAware.Call()
}

const (
	inputMouse    = 0
	inputKeyboard = 1

	mouseEventMove       = 0x0001
	mouseEventLeftDown   = 0x0002
	mouseEventLeftUp     = 0x0004
	mouseEventRightDown  = 0x0008
	mouseEventRightUp    = 0x0010
	mouseEventMiddleDown = 0x0020
	mouseEventMiddleUp   = 0x0040
	mouseEventWheel      = 0x0800
	mouseEventAbsolute   = 0x8000

	keyEventKeyUp   = 0x0002
	keyEventUnicode = 0x0004

	smCXScreen = 0
	smCYScreen = 1
)

type mouseInput struct {
	dx          int32
	dy          int32
	mouseData   uint32
	dwFlags     uint32
	time        uint32
	dwExtraInfo uintptr
}

type keybdInput struct {
	wVk         uint16
	wScan       uint16
	dwFlags     uint32
	time        uint32
	dwExtraInfo uintptr
}

// inputStruct matches the 64-bit Windows INPUT union layout (40 bytes total).
type inputStruct struct {
	inputType uint32
	_         uint32 // padding on 64-bit
	mi        mouseInput
}

func makeMouseInput(mi mouseInput) inputStruct {
	return inputStruct{inputType: inputMouse, mi: mi}
}

func makeKeyInput(ki keybdInput) inputStruct {
	var inp inputStruct
	inp.inputType = inputKeyboard
	*(*keybdInput)(unsafe.Pointer(&inp.mi)) = ki
	return inp
}

func sendInputs(inputs []inputStruct) {
	if len(inputs) == 0 {
		return
	}
	_, _, _ = procSendInput.Call(
		uintptr(len(inputs)),
		uintptr(unsafe.Pointer(&inputs[0])),
		unsafe.Sizeof(inputs[0]),
	)
}

func GetScreenSize() (int, int) {
	w, _, _ := procGetSystemMetrics.Call(smCXScreen)
	h, _, _ := procGetSystemMetrics.Call(smCYScreen)
	if w == 0 {
		w = 1920
	}
	if h == 0 {
		h = 1080
	}
	return int(w), int(h)
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func MouseMove(xNorm, yNorm float64) {
	ax := int32(clamp01(xNorm) * 65535)
	ay := int32(clamp01(yNorm) * 65535)
	sendInputs([]inputStruct{
		makeMouseInput(mouseInput{dx: ax, dy: ay, dwFlags: mouseEventMove | mouseEventAbsolute}),
	})
}

func MouseButton(action, button string, hasPos bool, xNorm, yNorm float64) {
	if hasPos {
		MouseMove(xNorm, yNorm)
	}
	downFlag := uint32(mouseEventLeftDown)
	upFlag := uint32(mouseEventLeftUp)
	switch button {
	case "right":
		downFlag = mouseEventRightDown
		upFlag = mouseEventRightUp
	case "middle":
		downFlag = mouseEventMiddleDown
		upFlag = mouseEventMiddleUp
	}

	switch action {
	case "down":
		sendInputs([]inputStruct{makeMouseInput(mouseInput{dwFlags: downFlag})})
	case "up":
		sendInputs([]inputStruct{makeMouseInput(mouseInput{dwFlags: upFlag})})
	case "click":
		sendInputs([]inputStruct{
			makeMouseInput(mouseInput{dwFlags: downFlag}),
			makeMouseInput(mouseInput{dwFlags: upFlag}),
		})
	case "dblclick":
		sendInputs([]inputStruct{
			makeMouseInput(mouseInput{dwFlags: downFlag}),
			makeMouseInput(mouseInput{dwFlags: upFlag}),
			makeMouseInput(mouseInput{dwFlags: downFlag}),
			makeMouseInput(mouseInput{dwFlags: upFlag}),
		})
	}
}

func MouseWheel(delta int32) {
	sendInputs([]inputStruct{
		makeMouseInput(mouseInput{mouseData: uint32(delta), dwFlags: mouseEventWheel}),
	})
}

var vkMap = map[string]uint16{
	"ctrl": 0x11, "control": 0x11, "lctrl": 0xA2, "rctrl": 0xA3,
	"alt": 0x12, "lalt": 0xA4, "ralt": 0xA5,
	"shift": 0x10, "lshift": 0xA0, "rshift": 0xA1,
	"win": 0x5B, "lwin": 0x5B, "meta": 0x5B, "rwin": 0x5C,
	"capslock": 0x14, "caps": 0x14,
	"return": 0x0D, "enter": 0x0D,
	"backspace": 0x08, "tab": 0x09, "escape": 0x1B, "esc": 0x1B,
	"space": 0x20, " ": 0x20, "delete": 0x2E, "del": 0x2E, "insert": 0x2D,
	"home": 0x24, "end": 0x23, "pageup": 0x21, "pagedown": 0x22,
	"arrowleft": 0x25, "left": 0x25,
	"arrowup": 0x26, "up": 0x26,
	"arrowright": 0x27, "right": 0x27,
	"arrowdown": 0x28, "down": 0x28,
	"f1": 0x70, "f2": 0x71, "f3": 0x72, "f4": 0x73,
	"f5": 0x74, "f6": 0x75, "f7": 0x76, "f8": 0x77,
	"f9": 0x78, "f10": 0x79, "f11": 0x7A, "f12": 0x7B,
}

func resolveVK(name string) (uint16, bool) {
	low := strings.ToLower(name)
	if vk, ok := vkMap[low]; ok {
		return vk, true
	}
	runes := []rune(name)
	if len(runes) == 1 {
		ret, _, _ := procVkKeyScanW.Call(uintptr(runes[0]))
		vk := uint16(ret & 0xFF)
		if vk != 0xFF && vk != 0 {
			return vk, true
		}
	}
	return 0, false
}

func KeyTap(name string) {
	vk, ok := resolveVK(name)
	if !ok {
		return
	}
	sendInputs([]inputStruct{
		makeKeyInput(keybdInput{wVk: vk}),
		makeKeyInput(keybdInput{wVk: vk, dwFlags: keyEventKeyUp}),
	})
}

func KeyCombo(keys []string) {
	var vks []uint16
	for _, k := range keys {
		if vk, ok := resolveVK(k); ok {
			vks = append(vks, vk)
		}
	}
	if len(vks) == 0 {
		return
	}
	var seq []inputStruct
	for _, vk := range vks {
		seq = append(seq, makeKeyInput(keybdInput{wVk: vk}))
	}
	for i := len(vks) - 1; i >= 0; i-- {
		seq = append(seq, makeKeyInput(keybdInput{wVk: vks[i], dwFlags: keyEventKeyUp}))
	}
	sendInputs(seq)
}

func TypeUnicode(text string) {
	if text == "" {
		return
	}
	var seq []inputStruct
	for _, r := range text {
		if r == '\n' {
			KeyTap("Enter")
			continue
		}
		seq = append(seq,
			makeKeyInput(keybdInput{wScan: uint16(r), dwFlags: keyEventUnicode}),
			makeKeyInput(keybdInput{wScan: uint16(r), dwFlags: keyEventUnicode | keyEventKeyUp}),
		)
	}
	sendInputs(seq)
}

type InputEvent struct {
	Type   string   `json:"type"`
	Action string   `json:"action"`
	Button string   `json:"button,omitempty"`
	X      *float64 `json:"x,omitempty"`
	Y      *float64 `json:"y,omitempty"`
	Delta  int32    `json:"delta,omitempty"`
	Key    string   `json:"key,omitempty"`
	Keys   []string `json:"keys,omitempty"`
	Text   string   `json:"text,omitempty"`
}

func HandleInputJSON(raw []byte) {
	var ev InputEvent
	if json.Unmarshal(raw, &ev) != nil {
		return
	}
	hasPos := ev.X != nil && ev.Y != nil
	var x, y float64
	if hasPos {
		x, y = *ev.X, *ev.Y
	}
	switch ev.Action {
	case "mouse_move":
		if hasPos {
			MouseMove(x, y)
		}
	case "mouse_down":
		MouseButton("down", ev.Button, hasPos, x, y)
	case "mouse_up":
		MouseButton("up", ev.Button, hasPos, x, y)
	case "mouse_click":
		MouseButton("click", ev.Button, hasPos, x, y)
	case "mouse_dblclick":
		MouseButton("dblclick", ev.Button, hasPos, x, y)
	case "mouse_wheel":
		MouseWheel(ev.Delta)
	case "key_tap":
		KeyTap(ev.Key)
	case "key_combo":
		KeyCombo(ev.Keys)
	case "type_text":
		TypeUnicode(ev.Text)
	}
}

// ShowAlertAsync displays a non-blocking Windows notice when a remote session connects.
func ShowAlertAsync(title, message string) {
	go func() {
		tPtr, _ := syscall.UTF16PtrFromString(title)
		mPtr, _ := syscall.UTF16PtrFromString(message)
		_, _, _ = procMessageBoxW.Call(0, uintptr(unsafe.Pointer(mPtr)), uintptr(unsafe.Pointer(tPtr)), 0x00000040|0x00040000)
	}()
}

// SetAutoStart registers or removes the client from HKCU Run autostart key.
func SetAutoStart(appName, exePath string, enable bool) error {
	key := `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
	var cmd *exec.Cmd
	if enable {
		cmd = exec.Command("reg", "add", key, "/v", appName, "/t", "REG_SZ", "/d", fmt.Sprintf(`"%s" --no-ui`, exePath), "/f")
	} else {
		cmd = exec.Command("reg", "delete", key, "/v", appName, "/f")
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Run()
}

// IsAutoStartEnabled checks whether the HKCU Run autostart entry exists.
func IsAutoStartEnabled(appName string) bool {
	key := `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
	cmd := exec.Command("reg", "query", key, "/v", appName)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Run() == nil
}
