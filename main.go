// J.AI: a local chat app for Ollama.
// Serves the embedded UI on 127.0.0.1, relays the few Ollama API calls the UI
// needs (so no browser CORS setup is required), and opens it in an Edge app window.
package main

import (
	_ "embed"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

// Only accept requests made by our own window (blocks other websites and DNS rebinding).
func trusted(r *http.Request) bool {
	if r.Host != addr && r.Host != "localhost:"+port {
		return false
	}
	if o := r.Header.Get("Origin"); o != "" && o != "http://"+addr && o != "http://localhost:"+port {
		return false
	}
	return true
}

func main() {
	ln, err := net.Listen("tcp", addr)
	if err != nil { // already running: just open another window
		openWindow()
		return
	}

	var last atomic.Int64
	last.Store(time.Now().Unix())
	touch := func() { last.Store(time.Now().Unix()) }

	target := ollamaURL()
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.FlushInterval = -1 // stream tokens as they arrive
	base := proxy.Director
	proxy.Director = func(r *http.Request) {
		base(r)
		r.Host = target.Host
		r.Header.Del("Origin")
		r.Header.Del("Referer")
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		w.Write([]byte(`{"error":"Couldn't reach Ollama. Make sure it's running."}`))
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		if !trusted(r) || !allowedAPI[r.URL.Path] {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		touch()
		proxy.ServeHTTP(w, r)
		touch()
	})
	guard := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !trusted(r) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			touch()
			h(w, r)
		}
	}
	mux.HandleFunc("/jai/info", guard(infoHandler))
	mux.HandleFunc("/jai/tool", guard(toolHandler))
	mux.HandleFunc("/jai/optimize", guard(optimizeHandler))
	mux.HandleFunc("/jai/size", guard(sizeHandler))
	mux.HandleFunc("/jai/mcp", guard(mcpHandler))
	mux.HandleFunc("/jai/mcp/call", guard(mcpCallHandler))
	mux.HandleFunc("/ping", func(w http.ResponseWriter, r *http.Request) {
		if trusted(r) {
			touch()
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if !trusted(r) || r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		touch()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Write(page)
	})

	go (&http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}).Serve(ln)

	defer mcpStopAll()
	browserExited := openWindow()
	started := time.Now()
	for {
		select {
		case <-browserExited:
			// Our own app window closed (it ran for a while, so it wasn't a hand-off).
			if time.Since(started) > 8*time.Second {
				return
			}
			browserExited = nil
		case <-time.After(5 * time.Second):
		}
		// Fallback: quit once no window has pinged for a while.
		if time.Now().Unix()-last.Load() > 150 {
			return
		}
	}
}

// openWindow opens the UI in an Edge (or Chrome) app window with its own profile,
// so chats are stored separately and the window looks like a normal desktop app.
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
