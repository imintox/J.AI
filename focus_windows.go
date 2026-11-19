//go:build windows

package main

import (
	"syscall"
	"unsafe"
)

var (
	fUser32       = syscall.NewLazyDLL("user32.dll")
	fEnumWindows  = fUser32.NewProc("EnumWindows")
	fGetText      = fUser32.NewProc("GetWindowTextW")
	fGetClass     = fUser32.NewProc("GetClassNameW")
	fIsVisible    = fUser32.NewProc("IsWindowVisible")
	fIsIconic     = fUser32.NewProc("IsIconic")
	fShowWindow   = fUser32.NewProc("ShowWindow")
	fSetForegrnd  = fUser32.NewProc("SetForegroundWindow")
	fMessageBox   = fUser32.NewProc("MessageBoxW")
	fAllowSetFore = fUser32.NewProc("AllowSetForegroundWindow")
)

// focusWindow brings the existing J.AI app window to the front. It reports false when
// no J.AI window is open. The app window is the only one titled exactly "J.AI": a
// normal browser tab adds the browser's name to its title.
func focusWindow() bool {
	var found uintptr
	cb := syscall.NewCallback(func(h, _ uintptr) uintptr {
		if v, _, _ := fIsVisible.Call(h); v == 0 {
			return 1
		}
		buf := make([]uint16, 64)
		fGetClass.Call(h, uintptr(unsafe.Pointer(&buf[0])), 64)
		if syscall.UTF16ToString(buf) != "Chrome_WidgetWin_1" {
			return 1
		}
		fGetText.Call(h, uintptr(unsafe.Pointer(&buf[0])), 64)
		if syscall.UTF16ToString(buf) != "J.AI" {
			return 1
		}
		found = h
		return 0
	})
	fEnumWindows.Call(cb, 0)
	if found == 0 {
		return false
	}
	if min, _, _ := fIsIconic.Call(found); min != 0 {
		fShowWindow.Call(found, 9) // SW_RESTORE
	}
	fSetForegrnd.Call(found)
	return true
}

// allowFocus lets the already-running copy take the foreground on our behalf.
func allowFocus() { fAllowSetFore.Call(^uintptr(0)) } // ASFW_ANY

func alert(text string) {
	fMessageBox.Call(0, uintptr(unsafe.Pointer(u16(text))), uintptr(unsafe.Pointer(u16("J.AI"))), 0x30|0x40000)
}
