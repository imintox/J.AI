package main

// A browser the AI can drive. It is a separate, headless Edge/Chrome with its own empty profile
// (none of the user's sign-ins), controlled over the DevTools protocol. The app shows what it
// is doing as live screenshots in the side panel.

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

type browser struct {
	mu      sync.Mutex // one action at a time
	cmd     *exec.Cmd
	conn    net.Conn
	rd      *bufio.Reader
	nextID  int
	lastUse time.Time
	url     string
	title   string
}

var br browser

// killLeftover ends a headless browser left behind by a copy of J.AI that did not exit cleanly;
// it would otherwise keep the profile locked.
func killLeftover(profile string) {
	var c *exec.Cmd
	if runtime.GOOS == "windows" {
		c = exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", `Get-CimInstance Win32_Process -Filter "Name='msedge.exe' OR Name='chrome.exe'" | Where-Object { $_.CommandLine -like '*\J.AI\browser*' -and $_.CommandLine -like '*--headless*' } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }`)
	} else {
		c = exec.Command("pkill", "-f", "user-data-dir="+profile)
	}
	hide(c)
	c.Run()
	time.Sleep(300 * time.Millisecond)
}

func browserExe() string {
	if p := os.Getenv("JAI_BROWSER"); p != "" {
		return p
	}
	pf, pf86, lad := os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("LOCALAPPDATA")
	for _, p := range []string{ // Chrome first, Edge when Chrome is not installed
		filepath.Join(pf, `Google\Chrome\Application\chrome.exe`), filepath.Join(pf86, `Google\Chrome\Application\chrome.exe`), filepath.Join(lad, `Google\Chrome\Application\chrome.exe`),
		filepath.Join(pf86, `Microsoft\Edge\Application\msedge.exe`), filepath.Join(pf, `Microsoft\Edge\Application\msedge.exe`),
		"/usr/bin/google-chrome", "/usr/bin/chromium", "/usr/bin/chromium-browser",
	} {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

func (b *browser) stop() {
	if b.conn != nil {
		b.conn.Close()
		b.conn = nil
	}
	if b.cmd != nil {
		killTree(b.cmd)
		b.cmd = nil
	}
	b.url, b.title = "", ""
}

// start launches the browser when needed and connects to its first page.
func (b *browser) start() error {
	if b.conn != nil {
		return nil
	}
	exe := browserExe()
	if exe == "" {
		return errors.New("no Edge or Chrome was found on this PC")
	}
	profile := filepath.Join(dataDir(), "browser")
	os.MkdirAll(profile, 0o755)
	// A browser left from an earlier session (or one that did not exit when it was closed) holds
	// the profile, and a new one would hand over to it and quit. End it first.
	killLeftover(profile)
	portFile := filepath.Join(profile, "DevToolsActivePort")
	os.Remove(portFile)
	args := []string{"--headless=new", "--remote-debugging-port=0", "--user-data-dir=" + profile, "--no-first-run", "--no-default-browser-check",
		"--disable-extensions", "--disable-sync", "--mute-audio", "--window-size=1280,800", "--disable-features=Translate", "about:blank"}
	if os.Getenv("JAI_BROWSER_NOSANDBOX") != "" {
		args = append([]string{"--no-sandbox"}, args...)
	}
	cmd := exec.Command(exe, args...)
	hide(cmd)
	if err := cmd.Start(); err != nil {
		return errors.New("the browser could not be started")
	}
	b.cmd = cmd
	go cmd.Wait()
	var port string
	for i := 0; i < 160 && port == ""; i++ { // up to 20 s: a cold start on a busy PC can be slow
		time.Sleep(125 * time.Millisecond)
		if d, err := os.ReadFile(portFile); err == nil {
			port = strings.TrimSpace(strings.SplitN(string(d), "\n", 2)[0])
		}
	}
	if port == "" {
		b.stop()
		return errors.New("the browser did not start in time")
	}
	var targets []struct {
		Type string `json:"type"`
		WS   string `json:"webSocketDebuggerUrl"`
	}
	for i := 0; i < 20; i++ {
		if resp, err := http.Get("http://127.0.0.1:" + port + "/json/list"); err == nil {
			json.NewDecoder(resp.Body).Decode(&targets)
			resp.Body.Close()
			if len(targets) > 0 {
				break
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	ws := ""
	for _, t := range targets {
		if t.Type == "page" {
			ws = t.WS
			break
		}
	}
	u, err := url.Parse(ws)
	if ws == "" || err != nil {
		b.stop()
		return errors.New("couldn't connect to the browser")
	}
	conn, err := net.DialTimeout("tcp", u.Host, 5*time.Second)
	if err != nil {
		b.stop()
		return err
	}
	key := make([]byte, 16)
	rand.Read(key)
	fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", u.RequestURI(), u.Host, base64.StdEncoding.EncodeToString(key))
	rd := bufio.NewReaderSize(conn, 1<<16)
	resp, err := http.ReadResponse(rd, nil)
	if err != nil || resp.StatusCode != 101 {
		conn.Close()
		b.stop()
		return errors.New("couldn't connect to the browser")
	}
	b.conn, b.rd = conn, rd
	b.call("Page.enable", nil, 5*time.Second)
	return nil
}

func (b *browser) send(payload []byte) error {
	hdr := []byte{0x81}
	n := len(payload)
	switch {
	case n < 126:
		hdr = append(hdr, 0x80|byte(n))
	case n < 65536:
		hdr = append(hdr, 0x80|126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, 0x80|127)
		l := make([]byte, 8)
		binary.BigEndian.PutUint64(l, uint64(n))
		hdr = append(hdr, l...)
	}
	mask := make([]byte, 4)
	rand.Read(mask)
	out := append(hdr, mask...)
	for i, c := range payload {
		out = append(out, c^mask[i%4])
	}
	_, err := b.conn.Write(out)
	return err
}

// recv reads one whole message, answering pings and joining fragments.
func (b *browser) recv() ([]byte, error) {
	var msg []byte
	for {
		h := make([]byte, 2)
		if _, err := io.ReadFull(b.rd, h); err != nil {
			return nil, err
		}
		fin, op, n := h[0]&0x80 != 0, h[0]&0x0f, uint64(h[1]&0x7f)
		if n == 126 {
			x := make([]byte, 2)
			io.ReadFull(b.rd, x)
			n = uint64(binary.BigEndian.Uint16(x))
		} else if n == 127 {
			x := make([]byte, 8)
			io.ReadFull(b.rd, x)
			n = binary.BigEndian.Uint64(x)
		}
		if n > 64<<20 {
			return nil, errors.New("browser message too large")
		}
		p := make([]byte, n)
		if _, err := io.ReadFull(b.rd, p); err != nil {
			return nil, err
		}
		switch op {
		case 8:
			return nil, io.EOF
		case 9, 10:
			continue
		}
		msg = append(msg, p...)
		if fin {
			return msg, nil
		}
	}
}

func (b *browser) call(method string, params any, timeout time.Duration) (json.RawMessage, error) {
	b.nextID++
	id := b.nextID
	req, _ := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	b.conn.SetDeadline(time.Now().Add(timeout))
	if err := b.send(req); err != nil {
		b.stop()
		return nil, errors.New("the browser stopped responding")
	}
	for {
		m, err := b.recv()
		if err != nil {
			b.stop()
			return nil, errors.New("the browser stopped responding")
		}
		var r struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(m, &r) != nil || r.ID != id {
			continue // an event, or an answer to an older call
		}
		if r.Error != nil {
			return nil, errors.New(r.Error.Message)
		}
		return r.Result, nil
	}
}

func (b *browser) eval(js string, timeout time.Duration) (string, error) {
	res, err := b.call("Runtime.evaluate", map[string]any{"expression": js, "returnByValue": true, "awaitPromise": true}, timeout)
	if err != nil {
		return "", err
	}
	var r struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
		Exception *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	json.Unmarshal(res, &r)
	if r.Exception != nil {
		return "", errors.New("the page reported an error: " + r.Exception.Text)
	}
	if s, ok := r.Result.Value.(string); ok {
		return s, nil
	}
	out, _ := json.Marshal(r.Result.Value)
	return string(out), nil
}

func (b *browser) waitLoad() {
	time.Sleep(350 * time.Millisecond)
	for i := 0; i < 50; i++ {
		if s, err := b.eval("document.readyState", 3*time.Second); err != nil || s == "complete" {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
}

func allowedURL(raw string) (string, error) {
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", errors.New("only http and https pages can be opened")
	}
	if blockedHost(u.Hostname()) && os.Getenv("JAI_BROWSER_ALLOW_LOCAL") == "" {
		return "", errors.New("pages on this PC itself can't be opened")
	}
	return u.String(), nil
}

// snapJS numbers the things a person could click or type into and returns the readable page.
const snapJS = `(()=>{const vis=e=>{const r=e.getBoundingClientRect(),s=getComputedStyle(e);return r.width>1&&r.height>1&&s.visibility!=='hidden'&&s.display!=='none'};
document.querySelectorAll('[data-jai]').forEach(e=>e.removeAttribute('data-jai'));
const els=[...document.querySelectorAll('a[href],button,input:not([type=hidden]),textarea,select,[role=button],[role=link],[role=tab],[onclick],summary')].filter(vis).slice(0,90);
const list=els.map((e,i)=>{e.setAttribute('data-jai',i+1);const t=(e.innerText||e.value||e.placeholder||e.getAttribute('aria-label')||e.title||e.name||'').replace(/\s+/g,' ').trim().slice(0,70);const tag=e.tagName.toLowerCase();
return '['+(i+1)+'] '+(tag==='a'?'link':tag==='input'?(e.type||'text')+' field':tag==='textarea'?'text area':tag==='select'?'dropdown':'button')+(t?': '+t:'')+((tag==='input'||tag==='textarea')&&e.value&&e.type!=='password'?' (contains: '+String(e.value).slice(0,40)+')':'')});
const text=(document.body?document.body.innerText:'').replace(/\n{3,}/g,'\n\n').trim();
return JSON.stringify({url:location.href,title:document.title,text:text.slice(0,7000),more:text.length>7000,list,y:Math.round(scrollY),h:Math.round(document.documentElement.scrollHeight),vh:innerHeight})})()`

func (b *browser) snapshot() (string, error) {
	s, err := b.eval(snapJS, 10*time.Second)
	if err != nil {
		return "", err
	}
	var p struct {
		URL, Title, Text string
		More             bool
		List             []string
		Y, H, VH         int
	}
	json.Unmarshal([]byte(s), &p)
	if u, err := url.Parse(p.URL); err == nil && u.Hostname() != "" && blockedHost(u.Hostname()) && os.Getenv("JAI_BROWSER_ALLOW_LOCAL") == "" {
		b.call("Page.navigate", map[string]any{"url": "about:blank"}, 5*time.Second)
		return "", errors.New("the page tried to open something on this PC itself, which is not allowed")
	}
	b.url, b.title = p.URL, p.Title
	p.Text = tidyPage(p.Text)
	var sb strings.Builder
	fmt.Fprintf(&sb, "URL: %s\nTitle: %s\nScrolled to %d of %d px.\n\n%s", p.URL, p.Title, p.Y, p.H, p.Text)
	if p.More {
		sb.WriteString("\n[… more text below; scroll down to read on …]")
	}
	if len(p.List) > 0 {
		sb.WriteString("\n\nThings you can click or type into (use the number):\n" + strings.Join(p.List, "\n"))
	}
	return sb.String(), nil
}

// tidyPage joins runs of tiny lines (slot symbols, counters, icon labels) so the model reads
// "10 J Q K A" once instead of dozens of one-character lines, which can derail small models.
func tidyPage(t string) string {
	lines := strings.Split(t, "\n")
	out := make([]string, 0, len(lines))
	var run []string
	flush := func() {
		if len(run) >= 4 {
			j := strings.Join(run, " ")
			if len(j) > 160 {
				j = j[:160] + " …"
			}
			out = append(out, j)
		} else {
			out = append(out, run...)
		}
		run = run[:0]
	}
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l != "" && len([]rune(l)) <= 4 {
			run = append(run, l)
			continue
		}
		flush()
		out = append(out, l)
	}
	flush()
	return strings.TrimSpace(reBlank.ReplaceAllString(strings.Join(out, "\n"), "\n\n"))
}

// browserTool runs one browser action for the model and returns what the page now shows.
func browserTool(name, target, text, direction string, element int, submit bool) (string, error) {
	br.mu.Lock()
	defer br.mu.Unlock()
	if name != "browser_open" && br.conn == nil {
		return "", errors.New("no page is open yet. Use browser_open first")
	}
	if name == "browser_open" { // check the address before starting anything
		if _, err := allowedURL(target); err != nil {
			return "", err
		}
	}
	if err := br.start(); err != nil {
		time.Sleep(time.Second) // one more try: a browser that was just closed may still be exiting
		if err = br.start(); err != nil {
			return "", errors.New(err.Error() + ". Use fetch_url to read the page instead")
		}
	}
	br.lastUse = time.Now()
	sel := fmt.Sprintf(`document.querySelector('[data-jai="%d"]')`, element)
	switch name {
	case "browser_open":
		u, err := allowedURL(target)
		if err != nil {
			return "", err
		}
		res, err := br.call("Page.navigate", map[string]any{"url": u}, 30*time.Second)
		if err != nil {
			return "", err
		}
		var nav struct {
			ErrorText string `json:"errorText"`
		}
		json.Unmarshal(res, &nav)
		if nav.ErrorText != "" {
			return "", errors.New("the page could not be loaded (" + nav.ErrorText + ")")
		}
	case "browser_click":
		s, err := br.eval(`(()=>{const e=`+sel+`;if(!e)return 'missing';e.scrollIntoView({block:'center'});e.click();return 'ok'})()`, 10*time.Second)
		if err != nil {
			return "", err
		}
		if s == "missing" {
			return "", errors.New("that number is not on the page any more. Use the newest list")
		}
	case "browser_type":
		t, _ := json.Marshal(text)
		s, err := br.eval(`(()=>{const e=`+sel+`;if(!e)return 'missing';if(!('value' in e))return 'notfield';e.scrollIntoView({block:'center'});e.focus();
const d=Object.getOwnPropertyDescriptor(e.tagName==='TEXTAREA'?HTMLTextAreaElement.prototype:e.tagName==='SELECT'?HTMLSelectElement.prototype:HTMLInputElement.prototype,'value');d.set.call(e,`+string(t)+`);
e.dispatchEvent(new Event('input',{bubbles:true}));e.dispatchEvent(new Event('change',{bubbles:true}));return 'ok'})()`, 10*time.Second)
		if err != nil {
			return "", err
		}
		if s != "ok" {
			return "", errors.New("that number is not something you can type into. Use the newest list")
		}
		if submit {
			for _, typ := range []string{"keyDown", "keyUp"} {
				br.call("Input.dispatchKeyEvent", map[string]any{"type": typ, "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13, "text": "\r"}, 5*time.Second)
			}
		}
	case "browser_scroll":
		dy := "innerHeight*0.85"
		if strings.HasPrefix(strings.ToLower(direction), "u") {
			dy = "-innerHeight*0.85"
		}
		br.eval("window.scrollBy(0,"+dy+")", 5*time.Second)
	case "browser_back":
		br.eval("history.back()", 5*time.Second)
	default:
		return "", errors.New("unknown browser action")
	}
	if br.conn == nil {
		return "", errors.New("the browser stopped responding")
	}
	br.waitLoad()
	return br.snapshot()
}

func browserHandler(w http.ResponseWriter, r *http.Request) {
	switch strings.TrimPrefix(r.URL.Path, "/jai/browser/") {
	case "shot":
		br.mu.Lock()
		var img []byte
		if br.conn != nil {
			if res, err := br.call("Page.captureScreenshot", map[string]any{"format": "jpeg", "quality": 62}, 10*time.Second); err == nil {
				var s struct {
					Data string `json:"data"`
				}
				json.Unmarshal(res, &s)
				img, _ = base64.StdEncoding.DecodeString(s.Data)
			}
		}
		br.mu.Unlock()
		if len(img) == 0 {
			http.Error(w, "no page", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(img)
	case "state":
		if !br.mu.TryLock() { // busy with an action: answer from what is known
			writeJSON(w, map[string]any{"open": true, "busy": true})
			return
		}
		if br.conn != nil {
			if s, err := br.eval("JSON.stringify([location.href,document.title,document.readyState])", 3*time.Second); err == nil {
				var v []string
				if json.Unmarshal([]byte(s), &v) == nil && len(v) == 3 {
					if u, perr := url.Parse(v[0]); perr == nil && u.Hostname() != "" && blockedHost(u.Hostname()) && os.Getenv("JAI_BROWSER_ALLOW_LOCAL") == "" {
						br.call("Page.navigate", map[string]any{"url": "about:blank"}, 5*time.Second)
						v[0], v[1] = "about:blank", ""
					}
					br.url, br.title = v[0], v[1]
				}
			}
		}
		st := map[string]any{"open": br.conn != nil, "url": br.url, "title": br.title, "available": browserExe() != ""}
		br.mu.Unlock()
		writeJSON(w, st)
	case "input": // the user driving the browser by hand from the app's panel
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		var in struct {
			Type, Button, Key, Text, URL string
			X, Y, DX, DY                 float64
			W, H                         int
			Shift, Ctrl, Alt             bool
		}
		json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in)
		br.mu.Lock()
		defer br.mu.Unlock()
		if in.Type == "nav" {
			if _, err := allowedURL(in.URL); err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
		}
		if br.conn == nil && in.Type != "nav" && in.Type != "resize" {
			writeJSON(w, map[string]any{"error": "The browser isn't open. Type an address to start."})
			return
		}
		if err := br.start(); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		br.lastUse = time.Now()
		mod := 0
		if in.Alt {
			mod |= 1
		}
		if in.Ctrl {
			mod |= 2
		}
		if in.Shift {
			mod |= 8
		}
		t := 5 * time.Second
		var err error
		switch in.Type {
		case "click":
			btn := "left"
			if in.Button == "right" || in.Button == "middle" {
				btn = in.Button
			}
			br.call("Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": in.X, "y": in.Y}, t)
			br.call("Input.dispatchMouseEvent", map[string]any{"type": "mousePressed", "x": in.X, "y": in.Y, "button": btn, "clickCount": 1, "modifiers": mod}, t)
			_, err = br.call("Input.dispatchMouseEvent", map[string]any{"type": "mouseReleased", "x": in.X, "y": in.Y, "button": btn, "clickCount": 1, "modifiers": mod}, t)
		case "move":
			_, err = br.call("Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": in.X, "y": in.Y}, t)
		case "wheel":
			_, err = br.call("Input.dispatchMouseEvent", map[string]any{"type": "mouseWheel", "x": in.X, "y": in.Y, "deltaX": in.DX, "deltaY": in.DY}, t)
		case "text":
			if len(in.Text) > 5000 {
				in.Text = in.Text[:5000]
			}
			_, err = br.call("Input.insertText", map[string]any{"text": in.Text}, t)
		case "key":
			vk, ok := map[string]int{"Enter": 13, "Backspace": 8, "Tab": 9, "Escape": 27, "Delete": 46, "ArrowLeft": 37, "ArrowUp": 38, "ArrowRight": 39, "ArrowDown": 40, "Home": 36, "End": 35, "PageUp": 33, "PageDown": 34, " ": 32}[in.Key]
			if !ok && len(in.Key) == 1 { // shortcuts such as ctrl+a
				c := strings.ToUpper(in.Key)[0]
				if (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
					vk, ok = int(c), true
				}
			}
			if !ok {
				writeJSON(w, map[string]any{"ok": true})
				return
			}
			p := map[string]any{"type": "rawKeyDown", "key": in.Key, "windowsVirtualKeyCode": vk, "nativeVirtualKeyCode": vk, "modifiers": mod}
			if in.Key == "Enter" {
				p["type"], p["text"] = "keyDown", "\r"
			}
			if in.Ctrl && len(in.Key) == 1 {
				p["commands"] = map[string][]string{"a": {"selectAll"}, "c": {"copy"}, "x": {"cut"}, "z": {"undo"}}[strings.ToLower(in.Key)]
			}
			br.call("Input.dispatchKeyEvent", p, t)
			_, err = br.call("Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": in.Key, "windowsVirtualKeyCode": vk, "modifiers": mod}, t)
		case "nav":
			u, _ := allowedURL(in.URL)
			_, err = br.call("Page.navigate", map[string]any{"url": u}, 30*time.Second)
		case "back":
			_, err = br.eval("history.back()", t)
		case "forward":
			_, err = br.eval("history.forward()", t)
		case "reload":
			_, err = br.call("Page.reload", nil, t)
		case "resize":
			wd, ht := max(360, min(in.W, 1920)), max(300, min(in.H, 1400))
			_, err = br.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": wd, "height": ht, "deviceScaleFactor": 1, "mobile": false}, t)
		default:
			err = errors.New("unknown input")
		}
		if err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	case "close":
		if r.Method == http.MethodPost {
			br.mu.Lock()
			br.stop()
			br.mu.Unlock()
		}
		writeJSON(w, map[string]any{"ok": true})
	default:
		http.NotFound(w, r)
	}
}

// browserReaper closes the browser after ten idle minutes.
func browserReaper() {
	for range time.Tick(time.Minute) {
		br.mu.Lock()
		if br.conn != nil && time.Since(br.lastUse) > 10*time.Minute {
			br.stop()
		}
		br.mu.Unlock()
	}
}
