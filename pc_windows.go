//go:build windows

package main

// Seeing and controlling the PC: screen capture, mouse, keyboard, clipboard and notifications.
// Everything here is off until the user turns on PC control, and never runs for remote devices.

import (
	"errors"
	"image"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

var (
	pcUser32  = syscall.NewLazyDLL("user32.dll")
	pcGdi32   = syscall.NewLazyDLL("gdi32.dll")
	pGetDC    = pcUser32.NewProc("GetDC")
	pRelDC    = pcUser32.NewProc("ReleaseDC")
	pMetrics  = pcUser32.NewProc("GetSystemMetrics")
	pDPIAware = pcUser32.NewProc("SetProcessDPIAware")
	pSetCur   = pcUser32.NewProc("SetCursorPos")
	pSendIn   = pcUser32.NewProc("SendInput")
	pFgWin    = pcUser32.NewProc("GetForegroundWindow")
	pEnumW    = pcUser32.NewProc("EnumWindows")
	pWinText  = pcUser32.NewProc("GetWindowTextW")
	pWinVis   = pcUser32.NewProc("IsWindowVisible")
	pCompatDC = pcGdi32.NewProc("CreateCompatibleDC")
	pCompatBM = pcGdi32.NewProc("CreateCompatibleBitmap")
	pSelObj   = pcGdi32.NewProc("SelectObject")
	pBitBlt   = pcGdi32.NewProc("BitBlt")
	pGetBits  = pcGdi32.NewProc("GetDIBits")
	pDelObj   = pcGdi32.NewProc("DeleteObject")
	pDelDC    = pcGdi32.NewProc("DeleteDC")
)

func init() { pDPIAware.Call() } // real pixels, so clicks land where the screenshot shows

func screenSize() (int, int) {
	w, _, _ := pMetrics.Call(0)
	h, _, _ := pMetrics.Call(1)
	return int(w), int(h)
}

type bitmapInfoHeader struct {
	Size          uint32
	Width, Height int32
	Planes, Bits  uint16
	Compression   uint32
	SizeImage     uint32
	XPPM, YPPM    int32
	ClrUsed       uint32
	ClrImportant  uint32
}

// captureScreen grabs the primary screen.
func captureScreen() (*image.RGBA, error) {
	w, h := screenSize()
	if w <= 0 || h <= 0 {
		return nil, errors.New("couldn't read the screen size")
	}
	scr, _, _ := pGetDC.Call(0)
	if scr == 0 {
		return nil, errors.New("couldn't capture the screen")
	}
	defer pRelDC.Call(0, scr)
	mem, _, _ := pCompatDC.Call(scr)
	bmp, _, _ := pCompatBM.Call(scr, uintptr(w), uintptr(h))
	if mem == 0 || bmp == 0 {
		return nil, errors.New("couldn't capture the screen")
	}
	defer pDelDC.Call(mem)
	defer pDelObj.Call(bmp)
	old, _, _ := pSelObj.Call(mem, bmp)
	pBitBlt.Call(mem, 0, 0, uintptr(w), uintptr(h), scr, 0, 0, 0x00CC0020|0x40000000) // SRCCOPY | CAPTUREBLT
	pSelObj.Call(mem, old)
	bi := bitmapInfoHeader{Size: 40, Width: int32(w), Height: -int32(h), Planes: 1, Bits: 32}
	buf := make([]byte, w*h*4)
	if r, _, _ := pGetBits.Call(scr, bmp, 0, uintptr(h), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&bi)), 0); r == 0 {
		return nil, errors.New("couldn't read the screen picture")
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(buf); i += 4 { // BGRA to RGBA
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = buf[i+2], buf[i+1], buf[i], 255
	}
	return img, nil
}

func winTitle(h uintptr) string {
	b := make([]uint16, 200)
	pWinText.Call(h, uintptr(unsafe.Pointer(&b[0])), 200)
	return syscall.UTF16ToString(b)
}

// openWindows lists visible window titles, the active one first.
func openWindows() []string {
	var out []string
	fg, _, _ := pFgWin.Call()
	if t := winTitle(fg); t != "" {
		out = append(out, t+" (active)")
	}
	cb := syscall.NewCallback(func(h, _ uintptr) uintptr {
		if v, _, _ := pWinVis.Call(h); v != 0 && h != fg {
			if t := winTitle(h); t != "" && t != "Program Manager" && len(out) < 25 {
				out = append(out, t)
			}
		}
		return 1
	})
	pEnumW.Call(cb, 0)
	return out
}

type mouseInput struct {
	Type   uint32
	_      uint32
	Dx, Dy int32
	Data   uint32
	Flags  uint32
	Time   uint32
	Extra  uintptr
}

type keyInput struct {
	Type  uint32
	_     uint32
	Vk    uint16
	Scan  uint16
	Flags uint32
	Time  uint32
	Extra uintptr
	_     [8]byte
}

func sendKey(vk, scan uint16, flags uint32) {
	in := keyInput{Type: 1, Vk: vk, Scan: scan, Flags: flags}
	pSendIn.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
}

func sendMouse(flags, data uint32) {
	in := mouseInput{Type: 0, Flags: flags, Data: data}
	pSendIn.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
}

func pcClick(x, y int, button string, double bool) error {
	w, h := screenSize()
	if x < 0 || y < 0 || x >= w || y >= h {
		return errors.New("that point is outside the screen")
	}
	pSetCur.Call(uintptr(x), uintptr(y))
	time.Sleep(60 * time.Millisecond)
	down, up := uint32(0x0002), uint32(0x0004)
	switch button {
	case "right":
		down, up = 0x0008, 0x0010
	case "middle":
		down, up = 0x0020, 0x0040
	case "move":
		return nil
	}
	n := 1
	if double {
		n = 2
	}
	for i := 0; i < n; i++ {
		sendMouse(down, 0)
		time.Sleep(30 * time.Millisecond)
		sendMouse(up, 0)
		time.Sleep(70 * time.Millisecond)
	}
	return nil
}

func pcScroll(amount int) { sendMouse(0x0800, uint32(int32(amount*120))) }

func pcType(text string) error {
	for _, r := range text {
		if r == '\n' {
			sendKey(0x0D, 0, 0)
			sendKey(0x0D, 0, 2)
		} else if r == '\t' {
			sendKey(0x09, 0, 0)
			sendKey(0x09, 0, 2)
		} else {
			for _, u := range syscall.StringToUTF16(string(r)) {
				if u != 0 {
					sendKey(0, u, 4)   // KEYEVENTF_UNICODE
					sendKey(0, u, 4|2) // key up
				}
			}
		}
		time.Sleep(6 * time.Millisecond)
	}
	return nil
}

var vkNames = map[string]uint16{"enter": 0x0D, "return": 0x0D, "tab": 0x09, "esc": 0x1B, "escape": 0x1B, "space": 0x20, "backspace": 0x08, "delete": 0x2E, "del": 0x2E, "insert": 0x2D,
	"home": 0x24, "end": 0x23, "pageup": 0x21, "pagedown": 0x22, "up": 0x26, "down": 0x28, "left": 0x25, "right": 0x27, "ctrl": 0x11, "control": 0x11, "alt": 0x12, "shift": 0x10, "win": 0x5B, "windows": 0x5B,
	"printscreen": 0x2C, "capslock": 0x14, "f1": 0x70, "f2": 0x71, "f3": 0x72, "f4": 0x73, "f5": 0x74, "f6": 0x75, "f7": 0x76, "f8": 0x77, "f9": 0x78, "f10": 0x79, "f11": 0x7A, "f12": 0x7B,
	"plus": 0xBB, "minus": 0xBD, "comma": 0xBC, "period": 0xBE, "slash": 0xBF}

// pcKey presses a key or a combination such as "ctrl+s" or "alt+tab".
func pcKey(combo string) error {
	var keys []uint16
	for _, part := range strings.Split(strings.ToLower(strings.ReplaceAll(combo, " ", "")), "+") {
		if part == "" {
			continue
		}
		vk, ok := vkNames[part]
		if !ok && len(part) == 1 {
			c := part[0]
			if c >= 'a' && c <= 'z' {
				vk, ok = uint16(c-'a')+0x41, true
			} else if c >= '0' && c <= '9' {
				vk, ok = uint16(c), true
			}
		}
		if !ok {
			return errors.New("unknown key: " + part)
		}
		keys = append(keys, vk)
	}
	if len(keys) == 0 || len(keys) > 4 {
		return errors.New("give a key such as enter, or a combination such as ctrl+s")
	}
	has := func(v uint16) bool {
		for _, k := range keys {
			if k == v {
				return true
			}
		}
		return false
	}
	if has(0x11) && has(0x12) && has(0x2E) { // ctrl+alt+del
		return errors.New("that combination is not allowed")
	}
	if has(0x5B) && has(0x4C) { // win+L locks the PC
		return errors.New("that combination is not allowed")
	}
	for _, k := range keys {
		sendKey(k, 0, 0)
		time.Sleep(20 * time.Millisecond)
	}
	for i := len(keys) - 1; i >= 0; i-- {
		sendKey(keys[i], 0, 2)
		time.Sleep(15 * time.Millisecond)
	}
	return nil
}

func pcNotify(title, text string) error {
	if trayNID.hWnd == 0 {
		return errors.New("notifications need the J.AI tray icon, which isn't running")
	}
	n := trayNID
	n.uFlags = 0x10 // NIF_INFO
	n.dwInfoFlags = 1
	for i := range n.szInfo {
		n.szInfo[i] = 0
	}
	for i := range n.szInfoTitle {
		n.szInfoTitle[i] = 0
	}
	t, m := syscall.StringToUTF16(title), syscall.StringToUTF16(text)
	if len(t) > 63 {
		t = append(t[:62], 0)
	}
	if len(m) > 255 {
		m = append(m[:254], 0)
	}
	copy(n.szInfoTitle[:], t)
	copy(n.szInfo[:], m)
	pShellNotifyIcon.Call(1, uintptr(unsafe.Pointer(&n))) // NIM_MODIFY
	return nil
}

func ps(script string, stdin string) (string, error) {
	c := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	hide(c)
	if stdin != "" {
		c.Stdin = strings.NewReader(stdin)
	}
	b, err := c.Output()
	return strings.TrimRight(string(b), "\r\n"), err
}

func clipRead() (string, error) {
	return ps("[Console]::OutputEncoding=[Text.Encoding]::UTF8; Get-Clipboard -Raw", "")
}

func clipWrite(text string) error {
	_, err := ps("[Console]::InputEncoding=[Text.Encoding]::UTF8; $t=[Console]::In.ReadToEnd(); Set-Clipboard -Value $t", text)
	return err
}

const pcSupported = true
