package main

// Minimal MCP (Model Context Protocol) client for stdio servers, using the same
// standard MCP client config format: {"mcpServers":{"name":{"command","args","env"}}}

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type mcpServerCfg struct {
	Command  string            `json:"command"`
	Args     []string          `json:"args"`
	Env      map[string]string `json:"env"`
	Disabled bool              `json:"disabled"`
	URL      string            `json:"url"`     // remote (Streamable HTTP) server
	Headers  map[string]string `json:"headers"` // e.g. {"Authorization": "Bearer ..."}
}
type mcpConfig struct {
	MCPServers map[string]mcpServerCfg `json:"mcpServers"`
}
type mcpTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
}
type rpcErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}
type rpcMsg struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *rpcErr         `json:"error,omitempty"`
}

type tailBuf struct {
	mu sync.Mutex
	b  []byte
}

func (t *tailBuf) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > 2000 {
		t.b = t.b[len(t.b)-2000:]
	}
	return len(p), nil
}
func (t *tailBuf) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(bytes.TrimSpace(t.b))
}

type mcpConn struct {
	Name    string    `json:"name"`
	Tools   []mcpTool `json:"tools"`
	Err     string    `json:"error,omitempty"`
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	wmu     sync.Mutex
	next    atomic.Int64
	waiters sync.Map
	dead    chan struct{}
	stderr  tailBuf
	cfg     mcpServerCfg
	// remote servers
	url     string
	headers map[string]string
	session string
	smu     sync.Mutex
}

// alive reports whether calls can be sent: a local server's process is still running,
// or the server is remote.
func (c *mcpConn) alive() bool {
	if c.url != "" {
		return c.Err == ""
	}
	if c.cmd == nil {
		return false
	}
	select {
	case <-c.dead:
		return false
	default:
		return true
	}
}

var mcpHTTP = &http.Client{Timeout: 3 * time.Minute}

// post sends one JSON-RPC message to a remote server and, for requests, returns the
// matching response, which may come as plain JSON or as an event stream.
func (c *mcpConn) post(msg map[string]any, wantID string) (rpcMsg, error) {
	b, _ := json.Marshal(msg)
	req, err := http.NewRequest("POST", c.url, bytes.NewReader(b))
	if err != nil {
		return rpcMsg{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	c.smu.Lock()
	if c.session != "" {
		req.Header.Set("Mcp-Session-Id", c.session)
	}
	c.smu.Unlock()
	resp, err := mcpHTTP.Do(req)
	if err != nil {
		return rpcMsg{}, err
	}
	defer resp.Body.Close()
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		c.smu.Lock()
		c.session = sid
		c.smu.Unlock()
	}
	if resp.StatusCode == http.StatusAccepted || wantID == "" {
		return rpcMsg{}, nil
	}
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return rpcMsg{}, errors.New("the server refused the sign-in (check the token in \"headers\")")
	}
	if resp.StatusCode == 404 && c.session != "" {
		c.smu.Lock()
		c.session = ""
		c.smu.Unlock()
		return rpcMsg{}, errSessionGone
	}
	if resp.StatusCode >= 400 {
		t, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return rpcMsg{}, errors.New("HTTP " + strconv.Itoa(resp.StatusCode) + " " + string(bytes.TrimSpace(t)))
	}
	match := func(line []byte) (rpcMsg, bool) {
		var m rpcMsg
		if json.Unmarshal(line, &m) == nil && string(bytes.Trim(m.ID, `"`)) == wantID && m.Method == "" {
			return m, true
		}
		return m, false
	}
	if !strings.Contains(resp.Header.Get("Content-Type"), "event-stream") {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		if m, ok := match(raw); ok {
			return m, nil
		}
		var batch []json.RawMessage
		if json.Unmarshal(raw, &batch) == nil {
			for _, x := range batch {
				if m, ok := match(x); ok {
					return m, nil
				}
			}
		}
		return rpcMsg{}, errors.New("the server sent an unexpected reply")
	}
	br := bufio.NewReaderSize(resp.Body, 1<<20)
	var data []byte
	for {
		line, err := br.ReadBytes('\n')
		t := bytes.TrimRight(line, "\r\n")
		switch {
		case bytes.HasPrefix(t, []byte("data:")):
			data = append(data, bytes.TrimPrefix(bytes.TrimPrefix(t, []byte("data:")), []byte(" "))...)
		case len(t) == 0 && len(data) > 0: // end of one event
			if m, ok := match(data); ok {
				return m, nil
			}
			data = data[:0]
		}
		if err != nil {
			if m, ok := match(data); ok {
				return m, nil
			}
			return rpcMsg{}, errors.New("the server closed the stream without a reply")
		}
	}
}

var errSessionGone = errors.New("session expired")

func (c *mcpConn) send(v any) error {
	if c.url != "" {
		m, _ := v.(map[string]any)
		_, err := c.post(m, "")
		return err
	}
	b, _ := json.Marshal(v)
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err := c.stdin.Write(append(b, '\n'))
	return err
}

func (c *mcpConn) request(method string, params any, timeout time.Duration) (json.RawMessage, error) {
	id := c.next.Add(1)
	if c.url != "" {
		m, err := c.post(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}, strconv.FormatInt(id, 10))
		if err != nil {
			return nil, err
		}
		if m.Error != nil {
			return nil, errors.New(m.Error.Message)
		}
		return m.Result, nil
	}
	ch := make(chan rpcMsg, 1)
	key := strconv.FormatInt(id, 10)
	c.waiters.Store(key, ch)
	defer c.waiters.Delete(key)
	if err := c.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return nil, errors.New(m.Error.Message)
		}
		return m.Result, nil
	case <-c.dead:
		msg := "server stopped"
		if s := c.stderr.String(); s != "" {
			msg += ": " + s
		}
		return nil, errors.New(msg)
	case <-time.After(timeout):
		return nil, errors.New("timed out")
	}
}

func (c *mcpConn) readLoop(r io.Reader) {
	br := bufio.NewReaderSize(r, 1<<20)
	for {
		line, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var m rpcMsg
			if json.Unmarshal(line, &m) == nil {
				if m.Method != "" && len(m.ID) > 0 { // request from the server
					if m.Method == "ping" {
						c.send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{}})
					} else {
						c.send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": rpcErr{-32601, "not supported"}})
					}
				} else if len(m.ID) > 0 {
					if ch, ok := c.waiters.Load(string(bytes.Trim(m.ID, `"`))); ok {
						ch.(chan rpcMsg) <- m
					}
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func startMCP(name string, s mcpServerCfg) *mcpConn {
	c := &mcpConn{Name: name, Tools: []mcpTool{}, dead: make(chan struct{}), cfg: s}
	if s.URL != "" {
		u, err := url.Parse(s.URL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			c.Err = "\"url\" must start with https://"
			return c
		}
		c.url, c.headers = s.URL, s.Headers
		return c.handshake(90 * time.Second)
	}
	if s.Command == "" {
		c.Err = "missing \"command\" (or \"url\" for a remote server)"
		return c
	}
	cmd := exec.Command(s.Command, s.Args...)
	cmd.Env = os.Environ()
	for k, v := range s.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	hide(cmd)
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	cmd.Stderr = &c.stderr
	if err := cmd.Start(); err != nil {
		c.Err = "couldn't start: " + err.Error()
		return c
	}
	c.cmd, c.stdin = cmd, stdin
	go c.readLoop(stdout)
	go func() { cmd.Wait(); close(c.dead) }()
	return c.handshake(90 * time.Second) // npx may need to download the server first
}

// handshake initializes the session and lists the server's tools.
func (c *mcpConn) handshake(timeout time.Duration) *mcpConn {
	c.Err = ""
	_, err := c.request("initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "J.AI", "version": "1.0"},
	}, timeout)
	if err != nil {
		c.Err = err.Error()
		killTree(c.cmd)
		return c
	}
	c.Tools = []mcpTool{}
	c.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	cursor := ""
	for i := 0; i < 20; i++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		res, err := c.request("tools/list", params, 30*time.Second)
		if err != nil {
			c.Err = "tools/list: " + err.Error()
			break
		}
		var r struct {
			Tools      []mcpTool `json:"tools"`
			NextCursor string    `json:"nextCursor"`
		}
		json.Unmarshal(res, &r)
		c.Tools = append(c.Tools, r.Tools...)
		if r.NextCursor == "" {
			break
		}
		cursor = r.NextCursor
	}
	return c
}

var (
	mcpMu     sync.Mutex
	mcpConns  = map[string]*mcpConn{}
	mcpLoaded bool
)

func mcpPath() string {
	d, err := os.UserConfigDir()
	if err != nil {
		d = "."
	}
	return filepath.Join(d, "J.AI", "mcp.json")
}

func mcpReadConfig() (string, mcpConfig) {
	b, err := os.ReadFile(mcpPath())
	if err != nil {
		b = []byte("{\n  \"mcpServers\": {}\n}\n")
	}
	var cfg mcpConfig
	json.Unmarshal(b, &cfg)
	return string(b), cfg
}

func mcpEnsure() {
	mcpMu.Lock()
	defer mcpMu.Unlock()
	if mcpLoaded {
		return
	}
	mcpLoaded = true
	_, cfg := mcpReadConfig()
	var wg sync.WaitGroup
	var mu sync.Mutex
	for name, s := range cfg.MCPServers {
		if s.Disabled {
			continue
		}
		wg.Add(1)
		go func(name string, s mcpServerCfg) {
			defer wg.Done()
			c := startMCP(name, s)
			mu.Lock()
			mcpConns[name] = c
			mu.Unlock()
		}(name, s)
	}
	wg.Wait()
}

func mcpStopAll() {
	mcpMu.Lock()
	defer mcpMu.Unlock()
	for _, c := range mcpConns {
		killTree(c.cmd)
	}
	mcpConns = map[string]*mcpConn{}
	mcpLoaded = false
}

func mcpStatus() map[string]any {
	text, _ := mcpReadConfig()
	mcpMu.Lock()
	list := []*mcpConn{}
	for _, c := range mcpConns {
		list = append(list, c)
	}
	mcpMu.Unlock()
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return map[string]any{"config": text, "path": mcpPath(), "servers": list}
}

func mcpHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost { // save new config and restart servers
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		var cfg mcpConfig
		if err := json.Unmarshal(body, &cfg); err != nil {
			writeJSON(w, map[string]any{"error": "Invalid JSON: " + err.Error()})
			return
		}
		os.MkdirAll(filepath.Dir(mcpPath()), 0o755)
		if err := os.WriteFile(mcpPath(), body, 0o644); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		mcpStopAll()
	}
	mcpEnsure()
	writeJSON(w, mcpStatus())
}

func mcpCallHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Server    string         `json:"server"`
		Tool      string         `json:"tool"`
		Arguments map[string]any `json:"arguments"`
	}
	if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil {
		writeJSON(w, map[string]any{"error": "bad request"})
		return
	}
	mcpEnsure()
	mcpMu.Lock()
	c := mcpConns[req.Server]
	if c != nil && !c.alive() && (c.url != "" || c.cmd != nil) {
		// the server stopped (crashed, or a remote session ended): start it again once
		c = startMCP(c.Name, c.cfg)
		mcpConns[c.Name] = c
	}
	mcpMu.Unlock()
	if c == nil || !c.alive() {
		msg := "MCP server \"" + req.Server + "\" isn't running"
		if c != nil && c.Err != "" {
			msg += ": " + c.Err
		}
		writeJSON(w, map[string]any{"error": msg})
		return
	}
	if req.Arguments == nil {
		req.Arguments = map[string]any{}
	}
	params := map[string]any{"name": req.Tool, "arguments": req.Arguments}
	res, err := c.request("tools/call", params, 3*time.Minute)
	if err == errSessionGone { // remote server forgot our session: sign in again and retry
		if c.handshake(30*time.Second).Err == "" {
			res, err = c.request("tools/call", params, 3*time.Minute)
		}
	}
	if err != nil {
		writeJSON(w, map[string]any{"error": err.Error()})
		return
	}
	var out struct {
		Content []struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			MimeType string          `json:"mimeType"`
			Resource json.RawMessage `json:"resource"`
		} `json:"content"`
		Structured json.RawMessage `json:"structuredContent"`
		IsError    bool            `json:"isError"`
	}
	json.Unmarshal(res, &out)
	var b bytes.Buffer
	for _, p := range out.Content {
		switch p.Type {
		case "text":
			b.WriteString(p.Text)
		case "resource":
			b.Write(p.Resource)
		default:
			b.WriteString("[" + p.Type + " " + p.MimeType + "]")
		}
		b.WriteString("\n")
	}
	if b.Len() == 0 && len(out.Structured) > 0 {
		b.Write(out.Structured)
	}
	writeJSON(w, map[string]any{"text": b.String(), "isError": out.IsError})
}
