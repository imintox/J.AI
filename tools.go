package main

// Built-in tools: web search, page reading, Python, plus app info and a speed tweak.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

const appVersion = "3.0.2"

const browserUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 Edg/131.0.0.0"

// outTransport is used by every tool that fetches from the web. It refuses to connect
// to this PC itself (loopback, 0.0.0.0) or link-local addresses after DNS lookup, so a
// page can't steer a model into reading local services through a hostname that points
// at 127.0.0.1, an odd IP spelling, or a redirect. Home-network addresses stay allowed.
var outTransport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	d := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second, Control: func(network, address string, _ syscall.RawConn) error {
		host, _, _ := net.SplitHostPort(address)
		if selfIP(net.ParseIP(host)) {
			if os.Getenv("HTTP_PROXY") == "" && os.Getenv("HTTPS_PROXY") == "" { // a proxy decides for itself
				return errors.New("connections to this computer itself are not allowed")
			}
		}
		return nil
	}}
	t.DialContext = d.DialContext
	return t
}()

// selfIP: addresses that reach this PC itself or link-local services.
func selfIP(ip net.IP) bool {
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast())
}

var webClient = &http.Client{Timeout: 20 * time.Second, Transport: outTransport}

func getPage(u string, limit int64) ([]byte, string, string, error) {
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return nil, "", "", err
	}
	req.Header.Set("User-Agent", browserUA)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/json,text/plain,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	resp, err := webClient.Do(req)
	if err != nil {
		return nil, "", "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, limit))
	if resp.StatusCode >= 400 {
		return b, "", "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return b, resp.Header.Get("Content-Type"), resp.Request.URL.String(), nil
}

/* ---------- web search ---------- */

type searchResult struct{ Title, URL, Snippet string }

var (
	reAnchor  = regexp.MustCompile(`(?is)<a\s([^>]*)>(.*?)</a>`)
	reHref    = regexp.MustCompile(`(?i)href="([^"]*)"`)
	reClass   = regexp.MustCompile(`(?i)class="([^"]*)"`)
	reTag     = regexp.MustCompile(`(?s)<[^>]*>`)
	reSpaces  = regexp.MustCompile(`[ \t\x{00a0}]+`)
	reNewl    = regexp.MustCompile(`\n\s*\n\s*\n+`)
	reBingH2  = regexp.MustCompile(`(?is)<h2[^>]*>\s*<a\s([^>]*)>(.*?)</a>`)
	reBingP   = regexp.MustCompile(`(?is)<p[^>]*>(.*?)</p>|<div class="b_caption[^"]*"[^>]*>(.*?)</div>`)
	reTitle   = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	reMain    = regexp.MustCompile(`(?is)<(?:main|article)\b[^>]*>.*</(?:main|article)>`)
	reBreaks  = regexp.MustCompile(`(?i)<(?:br|/p|/div|/li|/h[1-6]|/tr|/section|/article|/blockquote|/pre|li|h[1-6]|tr)\b[^>]*>`)
	reCell    = regexp.MustCompile(`(?i)</t[dh]>`)
	dropBlock []*regexp.Regexp
)

func init() {
	for _, t := range []string{"script", "style", "noscript", "svg", "head", "nav", "footer", "iframe", "template", "form", "aside", "button", "select"} {
		dropBlock = append(dropBlock, regexp.MustCompile(`(?is)<`+t+`\b[^>]*>.*?</`+t+`>`))
	}
}

func clean(s string) string {
	s = html.UnescapeString(reTag.ReplaceAllString(s, ""))
	return strings.TrimSpace(reSpaces.ReplaceAllString(strings.ReplaceAll(s, "\n", " "), " "))
}

func parseDDG(b []byte) []searchResult {
	var out []searchResult
	for _, m := range reAnchor.FindAllStringSubmatch(string(b), -1) {
		attrs := m[1]
		cls := ""
		if c := reClass.FindStringSubmatch(attrs); c != nil {
			cls = c[1]
		}
		switch {
		case strings.Contains(cls, "result__a"):
			href := ""
			if h := reHref.FindStringSubmatch(attrs); h != nil {
				href = html.UnescapeString(h[1])
			}
			if strings.HasPrefix(href, "//") {
				href = "https:" + href
			}
			if u, err := url.Parse(href); err == nil && strings.Contains(u.Host, "duckduckgo.com") {
				if real := u.Query().Get("uddg"); real != "" {
					href = real
				} else {
					continue // ad or internal link
				}
			}
			if strings.HasPrefix(href, "http") {
				out = append(out, searchResult{Title: clean(m[2]), URL: href})
			}
		case strings.Contains(cls, "result__snippet") && len(out) > 0 && out[len(out)-1].Snippet == "":
			out[len(out)-1].Snippet = clean(m[2])
		}
	}
	return out
}

func parseBing(b []byte) []searchResult {
	var out []searchResult
	chunks := strings.Split(string(b), `class="b_algo"`)
	for _, ch := range chunks[1:] {
		h := reBingH2.FindStringSubmatch(ch)
		if h == nil {
			continue
		}
		href := ""
		if x := reHref.FindStringSubmatch(h[1]); x != nil {
			href = html.UnescapeString(x[1])
		}
		if u, err := url.Parse(href); err == nil && strings.Contains(u.Host, "bing.com") {
			if v := u.Query().Get("u"); strings.HasPrefix(v, "a1") {
				if d, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(v[2:], "=")); err == nil {
					href = string(d)
				}
			}
		}
		if !strings.HasPrefix(href, "http") {
			continue
		}
		snip := ""
		if p := reBingP.FindStringSubmatch(ch); p != nil {
			snip = clean(p[1] + p[2])
		}
		out = append(out, searchResult{Title: clean(h[2]), URL: href, Snippet: snip})
	}
	return out
}

func webSearch(q string) (string, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return "", errors.New("empty query")
	}
	var res []searchResult
	if b, _, _, err := getPage("https://html.duckduckgo.com/html/?q="+url.QueryEscape(q), 2<<20); err == nil {
		res = parseDDG(b)
	}
	if len(res) == 0 {
		if b, _, _, err := getPage("https://www.bing.com/search?setlang=en&q="+url.QueryEscape(q), 3<<20); err == nil {
			res = parseBing(b)
		}
	}
	if len(res) == 0 {
		return "", errors.New("no results (search engines may be unreachable)")
	}
	if len(res) > 8 {
		res = res[:8]
	}
	var sb strings.Builder
	for i, r := range res {
		fmt.Fprintf(&sb, "%d. %s\n   %s\n   %s\n", i+1, r.Title, r.URL, r.Snippet)
	}
	return sb.String(), nil
}

/* ---------- read a web page ---------- */

func htmlToText(b []byte) (string, string) {
	s := string(b)
	title := ""
	if t := reTitle.FindStringSubmatch(s); t != nil {
		title = clean(t[1])
	}
	for _, re := range dropBlock {
		s = re.ReplaceAllString(s, " ")
	}
	if m := reMain.FindString(s); len(m) > 500 {
		s = m
	}
	s = reCell.ReplaceAllString(s, " | ")
	s = reBreaks.ReplaceAllString(s, "\n")
	s = html.UnescapeString(reTag.ReplaceAllString(s, " "))
	lines := strings.Split(s, "\n")
	var keep []string
	for _, l := range lines {
		l = strings.TrimSpace(reSpaces.ReplaceAllString(l, " "))
		if l != "" {
			keep = append(keep, l)
		}
	}
	return title, reNewl.ReplaceAllString(strings.Join(keep, "\n"), "\n\n")
}

func fetchURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", errors.New("invalid URL")
	}
	h := strings.ToLower(u.Hostname())
	if h == "localhost" || strings.HasPrefix(h, "127.") || h == "0.0.0.0" || h == "::1" {
		return "", errors.New("local addresses are not allowed")
	}
	b, ctype, final, err := getPage(u.String(), 4<<20)
	if err != nil {
		return "", err
	}
	ct := strings.ToLower(ctype)
	var title, text string
	switch {
	case strings.Contains(ct, "html") || (ct == "" && strings.Contains(strings.ToLower(string(b[:min(len(b), 512)])), "<html")):
		title, text = htmlToText(b)
	case strings.HasPrefix(ct, "text/") || strings.Contains(ct, "json") || strings.Contains(ct, "xml"):
		text = string(b)
	case strings.Contains(ct, "pdf"):
		return "", errors.New("this is a PDF, which can't be read yet")
	default:
		return "", errors.New("unsupported content type: " + ctype)
	}
	const max = 14000
	if len(text) > max {
		text = strings.ToValidUTF8(text[:max], "") + "\n…[truncated]"
	}
	return fmt.Sprintf("URL: %s\nTitle: %s\n\n%s", final, title, text), nil
}

/* ---------- web/API requests ---------- */

func blockedHost(h string) bool {
	h = strings.ToLower(strings.Trim(h, "[]"))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	if ip := net.ParseIP(h); ip != nil && (ip.IsLoopback() || ip.IsUnspecified()) {
		return true
	}
	if ips, err := net.LookupIP(h); err == nil {
		for _, ip := range ips {
			if ip.IsLoopback() || ip.IsUnspecified() {
				return true
			}
		}
	}
	return false
}

func httpRequest(method, raw string, headers map[string]string, body any) (string, error) {
	method = strings.ToUpper(strings.TrimSpace(method))
	if method == "" {
		method = "GET"
	}
	switch method {
	case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD":
	default:
		return "", errors.New("unsupported method " + method)
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("URL must start with http:// or https://")
	}
	if blockedHost(u.Hostname()) {
		return "", errors.New("requests to this computer itself are not allowed")
	}
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	default:
		j, _ := json.Marshal(b)
		rd = strings.NewReader(string(j))
		if headers == nil {
			headers = map[string]string{}
		}
		if _, ok := headers["Content-Type"]; !ok {
			headers["Content-Type"] = "application/json"
		}
	}
	req, err := http.NewRequest(method, u.String(), rd)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "J.AI/"+appVersion)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Timeout: 30 * time.Second, Transport: outTransport, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 || blockedHost(r.URL.Hostname()) {
			return errors.New("redirect blocked")
		}
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	text := string(b)
	if len(text) > 15000 {
		text = text[:15000] + "\n…[truncated]"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "HTTP %s\n", resp.Status)
	for _, h := range []string{"Content-Type", "Location", "Retry-After"} {
		if v := resp.Header.Get(h); v != "" {
			fmt.Fprintf(&sb, "%s: %s\n", h, v)
		}
	}
	sb.WriteString("\n" + text)
	return sb.String(), nil
}

/* ---------- Python ---------- */

var pyOnce sync.Once
var pyPath string
var pyArgs []string

func findPython() string {
	pyOnce.Do(func() {
		for _, c := range []struct {
			name string
			pre  []string
		}{{"py", []string{"-3"}}, {"python", nil}, {"python3", nil}} {
			p, err := exec.LookPath(c.name)
			if err != nil || strings.Contains(strings.ToLower(p), `\windowsapps\`) {
				continue // skip the Microsoft Store placeholder
			}
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			cmd := exec.CommandContext(ctx, p, append(append([]string{}, c.pre...), "-c", "print(6*7)")...)
			hide(cmd)
			out, err := cmd.Output()
			cancel()
			if err == nil && strings.TrimSpace(string(out)) == "42" {
				pyPath, pyArgs = p, c.pre
				return
			}
		}
	})
	return pyPath
}

type capBuf struct {
	b    []byte
	full bool
}

func (c *capBuf) Write(p []byte) (int, error) {
	if room := 20000 - len(c.b); room > 0 {
		if len(p) > room {
			c.b, c.full = append(c.b, p[:room]...), true
		} else {
			c.b = append(c.b, p...)
		}
	} else {
		c.full = true
	}
	return len(p), nil
}

// stopWith makes a command end together with everything it started when ctx ends (Stop was
// pressed, or it ran out of time), and never hang on output held open by a leftover child.
func stopWith(cmd *exec.Cmd) {
	cmd.Cancel = func() error { killTree(cmd); return nil }
	cmd.WaitDelay = 2 * time.Second
}

func runPython(parent context.Context, code string) (string, error) {
	py := findPython()
	if py == "" {
		return "", errors.New("Python isn't installed on this PC")
	}
	dir, err := os.MkdirTemp("", "jai-py-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	f := filepath.Join(dir, "main.py")
	os.WriteFile(f, []byte(code), 0o644)
	ctx, cancel := context.WithTimeout(parent, 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, py, append(append([]string{}, pyArgs...), f)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PYTHONIOENCODING=utf-8", "PYTHONUTF8=1")
	hide(cmd)
	stopWith(cmd)
	var buf capBuf
	cmd.Stdout, cmd.Stderr = &buf, &buf
	if err = cmd.Run(); errors.Is(err, exec.ErrWaitDelay) {
		err = nil // the script finished; something it started is still open
	}
	out := string(buf.b)
	if buf.full {
		out += "\n…[output truncated]"
	}
	if ctx.Err() == context.DeadlineExceeded {
		out += "\n[stopped: took longer than 90s]"
	} else if err != nil {
		out += "\n[exit: " + err.Error() + "]"
	}
	if strings.TrimSpace(out) == "" {
		out = "(no output)"
	}
	return out, nil
}

/* ---------- handlers ---------- */

func toolHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	}
	if r.Method != http.MethodPost || json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req) != nil {
		writeJSON(w, map[string]any{"error": "bad request"})
		return
	}
	var a struct {
		Query     string            `json:"query"`
		URL       string            `json:"url"`
		Code      string            `json:"code"`
		Method    string            `json:"method"`
		Headers   map[string]string `json:"headers"`
		Body      any               `json:"body"`
		Root      string            `json:"root"`
		Path      string            `json:"path"`
		Content   string            `json:"content"`
		Old       string            `json:"old_text"`
		New       string            `json:"new_text"`
		Command   string            `json:"command"`
		Start     int               `json:"start_line"`
		End       int               `json:"end_line"`
		Element   int               `json:"element"`
		Name      string            `json:"name"`
		Window    string            `json:"window"`
		Text      string            `json:"text"`
		Direction string            `json:"direction"`
		Submit    bool              `json:"submit"`
		Pattern   string            `json:"pattern"`
		Dest      string            `json:"destination"`
		Edits     []textEdit        `json:"edits"`
		ID        string            `json:"id"`
		Wait      int               `json:"wait_seconds"`
		Place     string            `json:"place"`
		Target    string            `json:"target"`
		Topic     string            `json:"topic"`
		X         int               `json:"x"`
		Y         int               `json:"y"`
		Amount    int               `json:"amount"`
		Double    bool              `json:"double"`
		Button    string            `json:"button"`
		Keys      string            `json:"keys"`
		Action    string            `json:"action"`
		Title     string            `json:"title"`
		To        string            `json:"to"`
		Subject   string            `json:"subject"`
		Glob      string            `json:"files"`
		Context   int               `json:"context"`
		NoCase    bool              `json:"ignore_case"`
		PathB     string            `json:"path_b"`
		Write     bool              `json:"write"`
		Width     int               `json:"width"`
		Height    int               `json:"height"`
	}
	json.Unmarshal(req.Args, &a)
	var text string
	var err error
	switch req.Name {
	case "web_search":
		text, err = webSearch(a.Query)
	case "fetch_url":
		text, err = fetchURL(a.URL)
	case "run_python":
		text, err = runPython(r.Context(), a.Code)
	case "http_request":
		text, err = httpRequest(a.Method, a.URL, a.Headers, a.Body)
	case "list_files", "read_file", "write_file", "edit_file", "search_files", "run_command":
		text, err = wsTool(r.Context(), req.Name, a.Root, a.Path, a.Content, a.Old, a.New, a.Query, a.Command, a.Start, a.End)
	case "browser_open", "browser_click", "browser_type", "browser_scroll", "browser_back":
		text, err = browserTool(req.Name, a.URL, a.Text, a.Direction, a.Element, a.Submit)
	case "wikipedia":
		text, err = wikipedia(a.Query + a.Topic)
	case "system_info":
		text, err = systemInfo()
	case "download_file":
		text, err = downloadFile(a.Root, a.URL, a.Path)
	case "grep":
		text, err = grepFiles(a.Root, a.Pattern, a.Glob, a.Context, a.NoCase)
	case "diff_files":
		text, err = diffFiles(a.Root, a.Path, a.PathB, a.Text)
	case "sql_query":
		text, err = sqlQuery(r.Context(), a.Root, a.Path, a.Query, a.Write)
	case "convert_image":
		text, err = convertImage(a.Root, a.Path, a.Dest, a.Width, a.Height)
	case "screenshot", "pc_click", "pc_type", "pc_key", "pc_scroll", "pc_file", "pc_command", "clipboard", "notify", "send_email", "open_app", "pc_windows", "pc_read", "pc_act":
		var img string
		text, img, _, err = pcTool(r.Context(), req.Name, pcArgs{X: a.X, Y: a.Y, Amount: a.Amount, Double: a.Double, Button: a.Button, Text: a.Text, Keys: a.Keys, Action: a.Action, Path: a.Path, Content: a.Content, Command: a.Command, Title: a.Title, To: a.To, Subject: a.Subject, Name: a.Name, Window: a.Window, Element: a.Element, Submit: a.Submit})
		if err == nil && img != "" {
			writeJSON(w, map[string]any{"text": text, "image": img})
			return
		}
	case "find_files":
		text, err = findFiles(a.Root, a.Pattern)
	case "multi_edit":
		text, err = multiEdit(a.Root, a.Path, a.Edits)
	case "delete_file":
		text, err = deleteFile(a.Root, a.Path)
	case "move_file":
		text, err = moveFile(a.Root, a.Path, a.Dest)
	case "read_document":
		text, err = readDocument(a.Root, a.Path)
	case "view_image":
		var img string
		text, img, err = viewImage(a.Root, a.Path)
		if err == nil {
			writeJSON(w, map[string]any{"text": text, "image": img})
			return
		}
	case "start_command":
		text, err = startBackground(a.Root, a.Command)
	case "command_output":
		text, err = commandOutput(a.ID, a.Wait)
	case "stop_command":
		text, err = stopCommand(a.ID)
	case "list_commands":
		writeJSON(w, map[string]any{"list": listBackground()})
		return
	case "open_on_pc":
		text, err = openOnPC(a.Root, a.Target)
	case "get_weather":
		text, err = getWeather(a.Place)
	case "undo_edit":
		text, err = undoEdit(a.Root, a.Path, a.Content == "force")
	default:
		err = errors.New("unknown tool")
	}
	if err != nil {
		writeJSON(w, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"text": text})
}

func infoHandler(w http.ResponseWriter, r *http.Request, remote bool) {
	gpuOnce.Do(loadGPU)
	writeJSON(w, map[string]any{
		"gpu":        gpuInfo,
		"python":     findPython() != "",
		"os":         runtime.GOOS,
		"browser":    browserExe() != "",
		"browserApp": map[bool]string{true: "Chrome", false: "Edge"}[strings.Contains(strings.ToLower(browserExe()), "chrome")],
		"optimized":  os.Getenv("OLLAMA_FLASH_ATTENTION") == "1" && os.Getenv("OLLAMA_KV_CACHE_TYPE") != "",
		"remote":     remote,
		"allowTools": !remote || remoteAllowsTools(),
		"version":    appVersion,
		"node":       hasTool("node"),
		"uv":         hasTool("uvx") || hasTool("uv"),
		"git":        hasTool("git"),
		"installed":  !remote && uninstallerPath() != "",
		"tray":       runtime.GOOS == "windows",
	})
}

// optimizeHandler saves Ollama's speed settings for the user (takes effect after Ollama restarts).
func optimizeHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, map[string]any{"error": "bad request"})
		return
	}
	if runtime.GOOS != "windows" {
		writeJSON(w, map[string]any{"error": "only supported on Windows"})
		return
	}
	for _, kv := range [][2]string{{"OLLAMA_FLASH_ATTENTION", "1"}, {"OLLAMA_KV_CACHE_TYPE", "q8_0"}} {
		c := exec.Command("setx", kv[0], kv[1])
		hide(c)
		if out, err := c.CombinedOutput(); err != nil {
			writeJSON(w, map[string]any{"error": strings.TrimSpace(string(out)) + " " + err.Error()})
			return
		}
	}
	writeJSON(w, map[string]any{"ok": true})
}

func hasTool(name string) bool { _, err := exec.LookPath(name); return err == nil }
