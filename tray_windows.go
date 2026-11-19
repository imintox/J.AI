//go:build windows

package main

// System tray icon: J.AI keeps running here after its window is closed.
// Left-click opens the window; right-click shows Open / Quit.

import (
	"runtime"
	"syscall"
	"unsafe"
)

var (
	user32  = syscall.NewLazyDLL("user32.dll")
	shell32 = syscall.NewLazyDLL("shell32.dll")
	kernel  = syscall.NewLazyDLL("kernel32.dll")

	pRegisterClassEx  = user32.NewProc("RegisterClassExW")
	pCreateWindowEx   = user32.NewProc("CreateWindowExW")
	pDefWindowProc    = user32.NewProc("DefWindowProcW")
	pGetMessage       = user32.NewProc("GetMessageW")
	pTranslateMessage = user32.NewProc("TranslateMessage")
	pDispatchMessage  = user32.NewProc("DispatchMessageW")
	pLoadIcon         = user32.NewProc("LoadIconW")
	pCreatePopupMenu  = user32.NewProc("CreatePopupMenu")
	pAppendMenu       = user32.NewProc("AppendMenuW")
	pTrackPopupMenu   = user32.NewProc("TrackPopupMenu")
	pDestroyMenu      = user32.NewProc("DestroyMenu")
	pGetCursorPos     = user32.NewProc("GetCursorPos")
	pSetForeground    = user32.NewProc("SetForegroundWindow")
	pPostMessage      = user32.NewProc("PostMessageW")
	pRegisterMessage  = user32.NewProc("RegisterWindowMessageW")
	pShellNotifyIcon  = shell32.NewProc("Shell_NotifyIconW")
	pGetModuleHandle  = kernel.NewProc("GetModuleHandleW")
)

type wndClassEx struct {
	cbSize                 uint32
	style                  uint32
	lpfnWndProc            uintptr
	cbClsExtra, cbWndExtra int32
	hInstance, hIcon       uintptr
	hCursor, hbrBackground uintptr
	lpszMenuName           *uint16
	lpszClassName          *uint16
	hIconSm                uintptr
}

type notifyIconData struct {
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

type trayPoint struct{ x, y int32 }

type trayMsgT struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      trayPoint
}

const trayCallback = 0x8000 + 1 // WM_APP + 1

var (
	trayNID    notifyIconData
	trayActive bool
)

func u16(s string) *uint16 { p, _ := syscall.UTF16PtrFromString(s); return p }

func startTray(onOpen, onQuit func()) bool {
	ready := make(chan bool, 1)
	go func() {
		runtime.LockOSThread()
		hInst, _, _ := pGetModuleHandle.Call(0)
		taskbarCreated, _, _ := pRegisterMessage.Call(uintptr(unsafe.Pointer(u16("TaskbarCreated"))))
		addIcon := func() bool {
			r, _, _ := pShellNotifyIcon.Call(0 /*NIM_ADD*/, uintptr(unsafe.Pointer(&trayNID)))
			return r != 0
		}
		proc := syscall.NewCallback(func(hwnd, m, w, l uintptr) uintptr {
			switch {
			case uint32(m) == trayCallback:
				switch uint32(l) & 0xffff {
				case 0x0202, 0x0203: // left button up, double click
					go onOpen()
				case 0x0205: // right button up
					menu, _, _ := pCreatePopupMenu.Call()
					pAppendMenu.Call(menu, 0, 1, uintptr(unsafe.Pointer(u16("Open J.AI"))))
					pAppendMenu.Call(menu, 0x800, 0, 0)
					pAppendMenu.Call(menu, 0, 2, uintptr(unsafe.Pointer(u16("Quit J.AI"))))
					var pt trayPoint
					pGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
					pSetForeground.Call(hwnd)
					cmd, _, _ := pTrackPopupMenu.Call(menu, 0x0100|0x0080|0x0002, uintptr(pt.x), uintptr(pt.y), 0, hwnd, 0)
					pPostMessage.Call(hwnd, 0, 0, 0)
					pDestroyMenu.Call(menu)
					if cmd == 1 {
						go onOpen()
					} else if cmd == 2 {
						go onQuit()
					}
				}
				return 0
			case taskbarCreated != 0 && m == taskbarCreated: // Explorer restarted
				addIcon()
				return 0
			}
			r, _, _ := pDefWindowProc.Call(hwnd, m, w, l)
			return r
		})
		cls := wndClassEx{lpfnWndProc: proc, hInstance: hInst, lpszClassName: u16("JAITrayWindow")}
		cls.cbSize = uint32(unsafe.Sizeof(cls))
		if r, _, _ := pRegisterClassEx.Call(uintptr(unsafe.Pointer(&cls))); r == 0 {
			ready <- false
			return
		}
		hwnd, _, _ := pCreateWindowEx.Call(0, uintptr(unsafe.Pointer(cls.lpszClassName)), uintptr(unsafe.Pointer(u16("J.AI"))), 0, 0, 0, 0, 0, 0, 0, hInst, 0)
		if hwnd == 0 {
			ready <- false
			return
		}
		icon, _, _ := pLoadIcon.Call(hInst, 1) // icon group 1 embedded in the exe
		if icon == 0 {
			icon, _, _ = pLoadIcon.Call(0, 32512) // default application icon
		}
		trayNID = notifyIconData{hWnd: hwnd, uID: 1, uFlags: 0x1 | 0x2 | 0x4, uCallbackMessage: trayCallback, hIcon: icon}
		trayNID.cbSize = uint32(unsafe.Sizeof(trayNID))
		copy(trayNID.szTip[:], syscall.StringToUTF16("J.AI (running)"))
		if !addIcon() {
			ready <- false
			return
		}
		trayActive = true
		ready <- true
		var m trayMsgT
		for {
			r, _, _ := pGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(r) <= 0 {
				return
			}
			pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			pDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
		}
	}()
	return <-ready
}

func removeTray() {
	if trayActive {
		trayActive = false
		pShellNotifyIcon.Call(2 /*NIM_DELETE*/, uintptr(unsafe.Pointer(&trayNID)))
	}
}
