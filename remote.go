package main

// Phone & API access.
//  - Off by default. When on, J.AI also listens on port 47812 for other devices.
//  - Only private networks are accepted (home Wi-Fi, Tailscale); internet addresses are refused.
//  - Devices pair once with a 6-digit code shown on the PC, then use a long random token
//    stored in an HttpOnly cookie. Only a hash of each token is saved.
//  - Other apps can send prompts through an OpenAI-compatible API with an API key.
//  - Running Python, web requests and MCP tools from other devices is off unless allowed.

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const remotePort = "47812"

//go:embed assets/mark.png
var markPNG []byte

type device struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Hash     string `json:"hash"`
	Created  int64  `json:"created"`
	LastSeen int64  `json:"lastSeen"`
}

type remoteCfg struct {
	Enabled    bool     `json:"enabled"`
	AllowTools bool     `json:"allowTools"`
	APIEnabled bool     `json:"apiEnabled"`
	APIKey     string   `json:"apiKey"`
	Startup    bool     `json:"startup"`
	Devices    []device `json:"devices"`
}

var (
	rcMu      sync.Mutex
	rc        remoteCfg
	remoteSrv *http.Server
	remoteErr string
	pairCode  string
	pairExp   time.Time
	pairFails int
	remoteH   http.Handler
)

func remotePath() string { return filepath.Join(dataDir(), "remote.json") }

func loadRemote() {
	if b, err := os.ReadFile(remotePath()); err == nil {
		json.Unmarshal(b, &rc)
	}
}

func saveRemoteLocked() {
	b, _ := json.MarshalIndent(rc, "", "  ")
	os.MkdirAll(dataDir(), 0o700)
	tmp := remotePath() + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		os.Rename(tmp, remotePath())
	}
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func randDigits(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	s := make([]byte, n)
	for i := range b {
		s[i] = '0' + b[i]%10
	}
	return string(s)
}

func hashTok(t string) string { h := sha256.Sum256([]byte(t)); return hex.EncodeToString(h[:]) }

var cgnat = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

// isPrivate accepts loopback, LAN, link-local and Tailscale (CGNAT) addresses only.
func isPrivate(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || cgnat.Contains(ip)
}

func lanAddresses() []string {
	out := []string{}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok || n.IP.To4() == nil || n.IP.IsLoopback() || n.IP.IsLinkLocalUnicast() || !isPrivate(n.IP) {
			continue
		}
		out = append(out, "http://"+n.IP.String()+":"+remotePort)
	}
	sort.Slice(out, func(i, j int) bool { // home Wi-Fi style addresses first
		return strings.Contains(out[i], "192.168.") && !strings.Contains(out[j], "192.168.")
	})
	return out
}

func startRemote() {
	rcMu.Lock()
	defer rcMu.Unlock()
	if remoteSrv != nil || remoteH == nil {
		return
	}
	ln, err := net.Listen("tcp", ":"+remotePort)
	if err != nil {
		remoteErr = "Couldn't open port " + remotePort + ": " + err.Error()
		return
	}
	remoteErr = ""
	remoteSrv = &http.Server{Handler: remoteH, ReadHeaderTimeout: 10 * time.Second}
	go remoteSrv.Serve(ln)
}

func stopRemote() {
	rcMu.Lock()
	defer rcMu.Unlock()
	if remoteSrv != nil {
		remoteSrv.Close()
		remoteSrv = nil
	}
}

func remoteEnabled() bool     { rcMu.Lock(); defer rcMu.Unlock(); return rc.Enabled }
func remoteAllowsTools() bool { rcMu.Lock(); defer rcMu.Unlock(); return rc.AllowTools }

func cookieDevice(r *http.Request) *device {
	c, err := r.Cookie("jai_auth")
	if err != nil || len(c.Value) < 32 {
		return nil
	}
	h := hashTok(c.Value)
	rcMu.Lock()
	defer rcMu.Unlock()
	for i := range rc.Devices {
		if subtle.ConstantTimeCompare([]byte(rc.Devices[i].Hash), []byte(h)) == 1 {
			now := time.Now().Unix()
			if now-rc.Devices[i].LastSeen > 300 {
				rc.Devices[i].LastSeen = now
				saveRemoteLocked()
			}
			return &rc.Devices[i]
		}
	}
	return nil
}

func apiKeyOK(r *http.Request) bool {
	a := r.Header.Get("Authorization")
	if !strings.HasPrefix(a, "Bearer ") {
		return false
	}
	k := strings.TrimSpace(a[7:])
	rcMu.Lock()
	defer rcMu.Unlock()
	return rc.APIEnabled && rc.APIKey != "" && subtle.ConstantTimeCompare([]byte(k), []byte(rc.APIKey)) == 1
}

// remoteGate wraps the handler served to other devices.
func remoteGate(app http.Handler, ollama http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		if ip := net.ParseIP(host); ip == nil || !isPrivate(ip) || !remoteEnabled() {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if o := r.Header.Get("Origin"); o != "" && o != "http://"+r.Host {
			http.Error(w, "forbidden", http.StatusForbidden) // blocks other websites (CSRF)
			return
		}
		// API clients (other apps) authenticate with the API key.
		if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			p := r.URL.Path
			okPath := strings.HasPrefix(p, "/v1/") || p == "/api/chat" || p == "/api/generate" || p == "/api/tags" || p == "/api/show" || p == "/api/ps" || p == "/api/version"
			if !apiKeyOK(r) || !okPath {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				w.Write([]byte(`{"error":"invalid API key, or the API is turned off in J.AI settings"}`))
				return
			}
			r.Header.Del("Authorization")
			lastRemote.Store(time.Now().Unix())
			ollama.ServeHTTP(w, r)
			return
		}
		switch r.URL.Path {
		case "/jai/pair":
			pairHandler(w, r)
			return
		case "/jai/logo.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(markPNG)
			return
		}
		if cookieDevice(r) == nil {
			if r.URL.Path == "/" && r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store")
				w.Write([]byte(pairPage))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"not paired"}`))
			return
		}
		lastRemote.Store(time.Now().Unix())
		app.ServeHTTP(w, r)
	})
}

func pairHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	var req struct{ Code, Name string }
	json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
	rcMu.Lock()
	open := pairCode != "" && time.Now().Before(pairExp)
	ok := open && subtle.ConstantTimeCompare([]byte(strings.TrimSpace(req.Code)), []byte(pairCode)) == 1
	if !ok {
		if open {
			pairFails++
			if pairFails >= 5 {
				pairCode = "" // too many wrong tries: the PC must make a new code
			}
		}
		rcMu.Unlock()
		time.Sleep(700 * time.Millisecond)
		msg := "Wrong code. Check the code on your PC and try again."
		if !open {
			msg = "Pairing isn't open. On your PC, open J.AI Settings → Phone & API → Pair a device."
		}
		writeJSON(w, map[string]any{"error": msg})
		return
	}
	token := randHex(32)
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = guessDevice(r.UserAgent())
	}
	if len(name) > 40 {
		name = name[:40]
	}
	now := time.Now().Unix()
	rc.Devices = append(rc.Devices, device{ID: randHex(6), Name: name, Hash: hashTok(token), Created: now, LastSeen: now})
	pairCode = ""
	saveRemoteLocked()
	rcMu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "jai_auth", Value: token, Path: "/", MaxAge: 400 * 24 * 3600, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	writeJSON(w, map[string]any{"ok": true})
}

func guessDevice(ua string) string {
	switch {
	case strings.Contains(ua, "iPhone"):
		return "iPhone"
	case strings.Contains(ua, "iPad"):
		return "iPad"
	case strings.Contains(ua, "Android"):
		return "Android phone"
	case strings.Contains(ua, "Mac OS"):
		return "Mac"
	case strings.Contains(ua, "Windows"):
		return "Windows PC"
	}
	return "Device"
}

// remoteConfigHandler is only reachable from the PC itself.
func remoteConfigHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var req struct {
			Enabled    *bool  `json:"enabled"`
			AllowTools *bool  `json:"allowTools"`
			APIEnabled *bool  `json:"apiEnabled"`
			Startup    *bool  `json:"startup"`
			Action     string `json:"action"`
			ID         string `json:"id"`
		}
		json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
		rcMu.Lock()
		if req.Enabled != nil {
			rc.Enabled = *req.Enabled
		}
		if req.AllowTools != nil {
			rc.AllowTools = *req.AllowTools
		}
		if req.APIEnabled != nil {
			rc.APIEnabled = *req.APIEnabled
			if rc.APIEnabled && rc.APIKey == "" {
				rc.APIKey = "jai-" + randHex(24)
			}
		}
		if req.Startup != nil {
			rc.Startup = *req.Startup
			setStartup(rc.Startup)
		}
		switch req.Action {
		case "pair":
			pairCode, pairExp, pairFails = randDigits(6), time.Now().Add(10*time.Minute), 0
		case "cancelPair":
			pairCode = ""
		case "newkey":
			rc.APIKey = "jai-" + randHex(24)
		case "revoke":
			for i, d := range rc.Devices {
				if d.ID == req.ID {
					rc.Devices = append(rc.Devices[:i], rc.Devices[i+1:]...)
					break
				}
			}
		}
		saveRemoteLocked()
		on := rc.Enabled
		rcMu.Unlock()
		if on {
			startRemote()
		} else {
			stopRemote()
		}
	}
	rcMu.Lock()
	devs := []map[string]any{}
	for _, d := range rc.Devices {
		devs = append(devs, map[string]any{"id": d.ID, "name": d.Name, "created": d.Created, "lastSeen": d.LastSeen})
	}
	out := map[string]any{
		"enabled": rc.Enabled, "allowTools": rc.AllowTools, "apiEnabled": rc.APIEnabled, "apiKey": rc.APIKey,
		"startup": rc.Startup, "devices": devs, "running": remoteSrv != nil, "error": remoteErr,
		"addresses": lanAddresses(), "port": remotePort,
	}
	if pairCode != "" && time.Now().Before(pairExp) {
		out["pairCode"] = pairCode
		out["pairExpires"] = pairExp.Unix()
	}
	rcMu.Unlock()
	writeJSON(w, out)
}

const pairPage = `<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Connect to J.AI</title>
<link rel="icon" href="/jai/logo.png"><style>
body{margin:0;min-height:100vh;display:grid;place-items:center;background:radial-gradient(circle at 50% 30%,#1c2a3a,#0b1118 70%);color:#e6edf5;font:15px/1.5 "Segoe UI",system-ui,-apple-system,Roboto,sans-serif}
.c{width:min(380px,calc(100vw - 32px));text-align:center}
img{width:96px;height:96px;filter:drop-shadow(0 0 18px rgba(46,160,240,.45))}
h1{font-size:24px;margin:10px 0 6px}p{color:#93a3b5;margin:0 0 20px;font-size:14px}
input{width:100%;box-sizing:border-box;background:#16202c;border:1px solid #283545;border-radius:12px;color:#e6edf5;font:inherit;padding:13px 14px;margin-bottom:10px;outline:none;text-align:center}
#code{font-size:28px;letter-spacing:10px;font-weight:600}
input:focus{border-color:#2a95f0}
button{width:100%;border:0;border-radius:12px;padding:13px;font:600 16px inherit;color:#fff;background:linear-gradient(135deg,#1e7fe6,#35c3f3);cursor:pointer}
#err{color:#ff8f8f;min-height:22px;font-size:14px;margin-top:10px}small{color:#5f6f82;display:block;margin-top:18px}
</style></head><body><div class="c"><img src="/jai/logo.png" alt=""><h1>Connect to J.AI</h1>
<p>On your PC, open J.AI → Settings → Phone &amp; API → <b>Pair a device</b>, then type the 6-digit code here.</p>
<form id="f"><input id="code" inputmode="numeric" autocomplete="one-time-code" maxlength="6" placeholder="••••••" required>
<input id="name" placeholder="Device name (optional)" maxlength="40"><button>Connect</button></form><div id="err"></div>
<small>This device will stay connected until you remove it on your PC.</small></div>
<script>document.getElementById('f').onsubmit=async e=>{e.preventDefault();const err=document.getElementById('err');err.textContent='';
try{const r=await fetch('/jai/pair',{method:'POST',body:JSON.stringify({code:document.getElementById('code').value,name:document.getElementById('name').value})});const j=await r.json();
if(j.ok)location.replace('/');else err.textContent=j.error||'Could not connect'}catch{err.textContent='Could not reach your PC'}}</script></body></html>`
