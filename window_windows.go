//go:build windows

package main

// Native app window: J.AI draws its interface in its own window (WebView2, the web
// engine built into Windows 10 and 11) instead of an Edge app window, so it has its own
// taskbar button, icon and title. If WebView2 can't start, the Edge/Chrome window is used.

import (
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	webview2 "github.com/jchv/go-webview2"
)

var (
	wvMu      sync.Mutex
	wv        webview2.WebView
	wvShow    = make(chan struct{}, 1)
	nativeBad atomic.Bool // WebView2 failed once: use the browser window from then on

	dwmapi   = syscall.NewLazyDLL("dwmapi.dll")
	pDwmAttr = dwmapi.NewProc("DwmSetWindowAttribute")
	wUser32  = syscall.NewLazyDLL("user32.dll")
	wShowWnd = wUser32.NewProc("ShowWindow")
	wIconic  = wUser32.NewProc("IsIconic")
	wForegnd = wUser32.NewProc("SetForegroundWindow")
)

// Links to other websites open in the default browser, not inside the app window.
const externalLinksJS = `(()=>{const ext=u=>{try{const x=new URL(u,location.href);if(x.origin===location.origin||!/^(https?|mailto):$/.test(x.protocol))return false;window.jaiOpenExternal(x.href);return true}catch(e){return false}};
const o=window.open;window.open=function(u,...r){if(u&&ext(String(u)))return null;return o.call(window,u,...r)};
document.addEventListener('click',e=>{const a=e.target.closest&&e.target.closest('a[href]');if(!a||a.hasAttribute('download'))return;const h=a.getAttribute('href')||'';if(!h||h[0]==='#'||/^(blob|data|javascript):/i.test(h))return;if(ext(a.href))e.preventDefault()},true)})()`

// runNativeWindow shows the app in its own window and returns when it is closed.
// It must run on the main thread. It reports false when WebView2 is not available.
func runNativeWindow() bool {
	if nativeBad.Load() {
		return false
	}
	w := webview2.NewWithOptions(webview2.WebViewOptions{
		AutoFocus: true,
		DataPath:  filepath.Join(os.Getenv("LOCALAPPDATA"), "J.AI", "webview"),
		WindowOptions: webview2.WindowOptions{
			Title:  "J.AI",
			Width:  1280,
			Height: 860,
			IconId: 1, // the icon embedded in J.AI.exe
			Center: true,
		},
	})
	if w == nil {
		nativeBad.Store(true)
		return false
	}
	hwnd := uintptr(w.Window())
	titleBar(hwnd, true)
	w.Bind("jaiOpenExternal", func(u string) { openExternal(u) })
	w.Bind("jaiTitleBar", func(dark bool) { titleBar(hwnd, dark) })
	w.Init(externalLinksJS)
	w.Navigate("http://" + addr + "/")
	wvMu.Lock()
	wv = w
	wvMu.Unlock()
	w.Run()
	wvMu.Lock()
	wv = nil
	wvMu.Unlock()
	w.Destroy()
	return true
}

// focusNative brings the open app window to the front.
func focusNative() bool {
	wvMu.Lock()
	w := wv
	wvMu.Unlock()
	if w == nil {
		return false
	}
	h := uintptr(w.Window())
	if min, _, _ := wIconic.Call(h); min != 0 {
		wShowWnd.Call(h, 9) // SW_RESTORE
	}
	wForegnd.Call(h)
	return true
}

// requestNativeWindow asks the main thread to open the app window.
func requestNativeWindow() bool {
	if nativeBad.Load() {
		return false
	}
	select {
	case wvShow <- struct{}{}:
	default:
	}
	return true
}

// titleBar paints the window frame to match the app: dark like the app, or light.
func titleBar(hwnd uintptr, dark bool) {
	on := int32(0)
	if dark {
		on = 1
	}
	pDwmAttr.Call(hwnd, 20, uintptr(unsafe.Pointer(&on)), 4) // DWMWA_USE_IMMERSIVE_DARK_MODE
	color := uint32(0x00FFFFFF)                              // COLORREF is 0x00BBGGRR
	if dark {
		color = 0x001F1F1F
	}
	pDwmAttr.Call(hwnd, 35, uintptr(unsafe.Pointer(&color)), 4) // DWMWA_CAPTION_COLOR (Windows 11)
}

// openExternal opens a web or mail link in the default browser or mail app.
func openExternal(raw string) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "mailto") {
		return
	}
	exec.Command("rundll32", "url.dll,FileProtocolHandler", u.String()).Start()
}
