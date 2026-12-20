// J.AI: a private desktop chat app for Ollama models.
// Serves the embedded UI on 127.0.0.1:47811 for the PC window, optionally on port 47812
// for paired devices, relays an allowlist of Ollama API calls, runs tools and MCP servers,
// and opens the UI in an Edge/Chrome app window.
package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed index.html
var page []byte

const port = "47811"
const addr = "127.0.0.1:" + port

var allowedAPI = map[string]bool{"/api/tags": true, "/api/chat": true, "/api/ps": true, "/api/show": true, "/api/version": true,
	"/api/pull": true, "/api/delete": true, "/api/generate": true}

func ollamaURL() *url.URL {
	h := os.Getenv("OLLAMA_HOST")
	if h == "" {
		h = "127.0.0.1:11434"
	}
	if !strings.Contains(h, "://") {
		h = "http://" + h
	}
	h = strings.Replace(h, "0.0.0.0", "127.0.0.1", 1)
	u, err := url.Parse(h)
	if err != nil || u.Host == "" {
		u, _ = url.Parse("http://127.0.0.1:11434")
	}
	if u.Port() == "" {
		u.Host += ":11434"
	}
	return u
}

// trusted: only our own PC window (blocks other websites and DNS rebinding).
func trusted(r *http.Request) bool {
	if r.Host != addr && r.Host != "localhost:"+port {
		return false
	}
	if o := r.Header.Get("Origin"); o != "" && o != "http://"+addr && o != "http://localhost:"+port {
		return false
	}
	// Browsers mark requests that other websites trigger (links, images, forms), even
	// ones without an Origin header.
	if s := r.Header.Get("Sec-Fetch-Site"); s == "cross-site" || s == "same-site" {
		return false
	}
	return true
}

var lastPing atomic.Int64

func touch() { lastPing.Store(time.Now().Unix()) }

func newProxy() *httputil.ReverseProxy {
	target := ollamaURL()
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.FlushInterval = -1 // stream tokens as they arrive
	base := proxy.Director
	proxy.Director = func(r *http.Request) {
		base(r)
		r.Host = target.Host
		r.Header.Del("Origin")
		r.Header.Del("Referer")
		r.Header.Del("Cookie")
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		w.Write([]byte(`{"error":"Couldn't reach Ollama. Make sure it's running."}`))
	}
	return proxy
}

// newMux builds the app routes. remote=true is the version served to paired devices,
// which can't change PC settings, delete models, or (unless allowed) run PC-side tools.
func newMux(remote bool, proxy http.Handler) http.Handler {
	mux := http.NewServeMux()
	guard := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !remote && !trusted(r) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			if !remote {
				touch()
			}
			h(w, r)
		}
	}
	localOnly := func(h http.HandlerFunc) http.HandlerFunc {
		if remote {
			return func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, map[string]any{"error": "This can only be changed on the PC running J.AI."})
			}
		}
		return guard(h)
	}
	mux.HandleFunc("/api/", guard(func(w http.ResponseWriter, r *http.Request) {
		if !allowedAPI[r.URL.Path] || (remote && r.URL.Path == "/api/delete") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		proxy.ServeHTTP(w, r)
		if !remote {
			touch()
		}
	}))
	mux.HandleFunc("/jai/info", guard(func(w http.ResponseWriter, r *http.Request) { infoHandler(w, r, remote) }))
	mux.HandleFunc("/jai/tool", guard(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		if remote {
			var h struct{ Name string }
			json.Unmarshal(body, &h)
			switch h.Name { // these act on the PC itself and never run for a phone or the API
			case "screenshot", "pc_click", "pc_type", "pc_key", "pc_scroll", "pc_file", "pc_command", "clipboard", "send_email", "system_info",
				"open_app", "pc_windows", "pc_read", "pc_act", "notify", "open_on_pc":
				writeJSON(w, map[string]any{"error": "This tool only works from the PC itself."})
				return
			}
			if h.Name != "web_search" && h.Name != "fetch_url" && !remoteAllowsTools() {
				writeJSON(w, map[string]any{"error": "This tool can only run from the PC. Allow it in J.AI Settings → Phone & API on the PC."})
				return
			}
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		toolHandler(w, r)
	}))
	mux.HandleFunc("/jai/size", guard(sizeHandler))
	mux.HandleFunc("/jai/state", guard(stateHandler))
	mux.HandleFunc("/jai/tasks", guard(tasksHandler))
	mux.HandleFunc("/jai/wake", guard(wakeHandler))
	mux.HandleFunc("/jai/update", guard(func(w http.ResponseWriter, r *http.Request) { updateHandler(w, r, remote) }))
	mux.HandleFunc("/jai/comfy/", guard(func(w http.ResponseWriter, r *http.Request) {
		if remote && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/packs") {
			writeJSON(w, map[string]any{"error": "Models can only be installed from the PC."})
			return
		}
		comfyHandler(w, r)
	}))
	mux.HandleFunc("/jai/mcp", guard(func(w http.ResponseWriter, r *http.Request) {
		if remote && r.Method != http.MethodGet {
			writeJSON(w, map[string]any{"error": "MCP servers can only be changed on the PC."})
			return
		}
		mcpHandler(w, r)
	}))
	mux.HandleFunc("/jai/mcp/call", guard(func(w http.ResponseWriter, r *http.Request) {
		if remote && !remoteAllowsTools() {
			writeJSON(w, map[string]any{"error": "MCP tools can only run from the PC. Allow them in J.AI Settings → Phone & API on the PC."})
			return
		}
		mcpCallHandler(w, r)
	}))
	mux.HandleFunc("/jai/optimize", localOnly(optimizeHandler))
	mux.HandleFunc("/jai/remote", localOnly(remoteConfigHandler))
	mux.HandleFunc("/jai/uninstall", localOnly(func(w http.ResponseWriter, r *http.Request) {
		un := uninstallerPath()
		if r.Method != http.MethodPost || un == "" {
			writeJSON(w, map[string]any{"error": "J.AI wasn't installed with the installer, so there is nothing to uninstall. Just delete J.AI.exe."})
			return
		}
		exec.Command(un, "/uninstall").Start()
		writeJSON(w, map[string]any{"ok": true})
	}))
	mux.HandleFunc("/jai/install", localOnly(func(w http.ResponseWriter, r *http.Request) {
		what := r.URL.Query().Get("what")
		id := wingetIDs[what]
		if what == "ollama" {
			id = ""
		}
		if r.Method != http.MethodPost || id == "" {
			writeJSON(w, map[string]any{"error": "unknown item"})
			return
		}
		if err := runVisible("J.AI - installing "+id, "winget install -e --id "+id+" --accept-source-agreements --accept-package-agreements"); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		instMark(what, true)
		writeJSON(w, map[string]any{"ok": true})
	}))
	mux.HandleFunc("/jai/quit", localOnly(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			return
		}
		writeJSON(w, map[string]any{"ok": true})
		go func() { time.Sleep(300 * time.Millisecond); shutdown(0) }()
	}))
	mux.HandleFunc("/jai/browser/", localOnly(browserHandler))
	mux.HandleFunc("/jai/pc", localOnly(pcSettingsHandler))
	mux.HandleFunc("/jai/installed", localOnly(installedHandler))
	mux.HandleFunc("/jai/extract", guard(extractHandler))
	mux.HandleFunc("/jai/lib/", guard(libHandler))
	mux.HandleFunc("/jai/show", localOnly(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-JAI", appVersion)
		if r.Method == http.MethodPost {
			go showWindow()
		}
		writeJSON(w, map[string]any{"ok": true})
	}))
	mux.HandleFunc("/ping", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-JAI", appVersion)
		if !remote && trusted(r) {
			touch()
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if (!remote && !trusted(r)) || r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		if !remote {
			touch()
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Write(page)
	})
	return mux
}

func shutdown(code int) {
	removeTray()
	flushState()
	mcpStopAll()
	br.stop()
	stopAllBackground()
	stopRemote()
	os.Exit(code)
}

// showWindow brings the open J.AI window to the front, or opens one when there is none.
var showMu sync.Mutex

func showWindow() {
	showMu.Lock()
	defer showMu.Unlock()
	if focusNative() || requestNativeWindow() {
		return
	}
	if !focusWindow() {
		openWindow()
		time.Sleep(1500 * time.Millisecond) // let the new window appear before the next request
	}
}

// watchBrowser quits J.AI when its browser window closes and nothing else needs it
// (only when there is no tray icon to keep it running).
func watchBrowser(closed <-chan struct{}, tray bool) {
	if closed == nil {
		return
	}
	started := time.Now()
	go func() {
		<-closed
		if !tray && time.Since(started) > 8*time.Second && !remoteEnabled() && !tasksActive() {
			shutdown(0)
		}
	}()
}

// handOff runs in a second copy of J.AI: it asks the running copy to show its window, then exits.
func handOff(background bool) {
	allowFocus()
	c := &http.Client{Timeout: 3 * time.Second}
	for i := 0; i < 12; i++ { // the first copy may still be starting
		path := "/jai/show"
		if background {
			path = "/ping"
		}
		req, _ := http.NewRequest("POST", "http://"+addr+path, nil)
		if resp, err := c.Do(req); err == nil {
			resp.Body.Close()
			if resp.Header.Get("X-JAI") != "" {
				return
			}
			break // something else answered on our port
		}
		time.Sleep(300 * time.Millisecond)
	}
	if !background {
		alert("J.AI couldn't start because another program is using port " + port + ".\n\nClose that program (or restart the PC) and open J.AI again.")
	}
}

func main() {
	background := false
	for _, a := range os.Args[1:] {
		if a == "--background" {
			background = true
		}
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil { // only one J.AI runs at a time: hand over to the copy that is already running
		handOff(background)
		return
	}
	loadState()
	loadRemote()
	loadTasks()
	loadUpdPrefs()
	startAutoUpdate(background) // the window waits for this before it can be used
	go idleUpdate()
	go stateSaver()
	go taskLoop()
	go browserReaper()
	touch()

	proxy := newProxy()
	remoteH = remoteGate(newMux(true, proxy), proxy)
	go (&http.Server{Handler: newMux(false, proxy), ReadHeaderTimeout: 10 * time.Second}).Serve(ln)
	if remoteEnabled() {
		startRemote()
	}

	tray := startTray(func() { showWindow() }, func() { shutdown(0) })
	go func() {
		// Keep running for phones while Phone & API access is on; otherwise quit once
		// no window has pinged for a while.
		for range time.Tick(5 * time.Second) {
			if !tray && !remoteEnabled() && !tasksActive() && time.Now().Unix()-lastPing.Load() > 150 {
				shutdown(0)
			}
		}
	}()
	if !background && !requestNativeWindow() {
		watchBrowser(openWindow(), tray)
	}
	// The main thread shows the native app window whenever one is asked for (on launch,
	// from the tray, or when J.AI is opened again). It returns here when it is closed.
	for range wvShow {
		select { // several requests while it was starting are one window
		case <-wvShow:
		default:
		}
		started := time.Now()
		if !runNativeWindow() {
			watchBrowser(openWindow(), tray) // WebView2 isn't available: use the browser window
			continue
		}
		if !tray && time.Since(started) > 8*time.Second && !remoteEnabled() && !tasksActive() {
			shutdown(0)
		}
	}
}

// openWindow opens the UI in an Edge (or Chrome) app window with its own profile.
func openWindow() <-chan struct{} {
	u := "http://" + addr + "/"
	profile := filepath.Join(os.Getenv("LOCALAPPDATA"), "J.AI", "window")
	pf, pf86, lad := os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("LOCALAPPDATA")
	candidates := []string{
		filepath.Join(pf86, `Microsoft\Edge\Application\msedge.exe`),
		filepath.Join(pf, `Microsoft\Edge\Application\msedge.exe`),
		filepath.Join(pf, `Google\Chrome\Application\chrome.exe`),
		filepath.Join(pf86, `Google\Chrome\Application\chrome.exe`),
		filepath.Join(lad, `Google\Chrome\Application\chrome.exe`),
	}
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			cmd := exec.Command(p, "--app="+u, "--user-data-dir="+profile, "--window-size=1280,860",
				"--no-first-run", "--no-default-browser-check", "--disable-features=Translate")
			if cmd.Start() == nil {
				done := make(chan struct{})
				go func() { cmd.Wait(); close(done) }()
				return done
			}
		}
	}
	exec.Command("rundll32", "url.dll,FileProtocolHandler", u).Start() // default browser
	return nil
}

// uninstallerPath returns uninstall.exe next to this exe when J.AI was installed with the installer.
func uninstallerPath() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	p := filepath.Join(filepath.Dir(exe), "uninstall.exe")
	if st, err := os.Stat(p); err != nil || st.IsDir() {
		return ""
	}
	return p
}
