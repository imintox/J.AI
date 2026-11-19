package main

// More tools for the models: file search by pattern, multi-edits, deleting and moving files
// (both undoable), reading images and documents from the workspace, long-running commands that
// keep going in the background (dev servers, watchers), opening things on the PC, and weather.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

var skipDirs = map[string]bool{".git": true, "node_modules": true, ".wrangler": true, "dist": true, "build": true, ".next": true, "__pycache__": true, ".venv": true, "venv": true, ".cache": true}

// globRe turns a pattern such as "src/**/*.js" or "*.css" into a regular expression.
func globRe(p string) (*regexp.Regexp, error) {
	p = filepath.ToSlash(strings.TrimSpace(p))
	if !strings.Contains(p, "/") {
		p = "**/" + p
	}
	var sb strings.Builder
	sb.WriteString("^")
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch {
		case c == '*' && i+1 < len(p) && p[i+1] == '*':
			i++
			if i+1 < len(p) && p[i+1] == '/' {
				i++
				sb.WriteString("(?:.*/)?")
			} else {
				sb.WriteString(".*")
			}
		case c == '*':
			sb.WriteString("[^/]*")
		case c == '?':
			sb.WriteString("[^/]")
		case c == '{':
			j := strings.IndexByte(p[i:], '}')
			if j < 0 {
				sb.WriteString(`\{`)
				continue
			}
			parts := strings.Split(p[i+1:i+j], ",")
			for k := range parts {
				parts[k] = regexp.QuoteMeta(parts[k])
			}
			sb.WriteString("(?:" + strings.Join(parts, "|") + ")")
			i += j
		default:
			sb.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	sb.WriteString("$")
	return regexp.Compile("(?i)" + sb.String())
}

func findFiles(root, pattern string) (string, error) {
	root, base, err := wsResolve(root, ".")
	if err != nil {
		return "", err
	}
	re, err := globRe(pattern)
	if err != nil || strings.TrimSpace(pattern) == "" {
		return "", errors.New("give a file pattern such as *.js or src/**/*.css")
	}
	type hit struct {
		p string
		t time.Time
	}
	var hits []hit
	filepath.Walk(base, func(p string, st os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if st.IsDir() {
			if p != base && skipDirs[st.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		r, _ := filepath.Rel(root, p)
		r = filepath.ToSlash(r)
		if re.MatchString(r) {
			hits = append(hits, hit{r, st.ModTime()})
		}
		if len(hits) > 2000 {
			return io.EOF
		}
		return nil
	})
	if len(hits) == 0 {
		return "No files match " + pattern + ".", nil
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].t.After(hits[j].t) }) // newest first
	var sb strings.Builder
	fmt.Fprintf(&sb, "%d files match %s (newest first):\n", len(hits), pattern)
	for i, h := range hits {
		if i == 300 {
			fmt.Fprintf(&sb, "… and %d more. Use a narrower pattern.\n", len(hits)-300)
			break
		}
		sb.WriteString(h.p + "\n")
	}
	return sb.String(), nil
}

type textEdit struct {
	Old string `json:"old_text"`
	New string `json:"new_text"`
	All bool   `json:"replace_all"`
}

// multiEdit applies several replacements to one file. All of them apply, or none do.
func multiEdit(root, rel string, edits []textEdit) (string, error) {
	root, p, err := wsResolve(root, rel)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", errors.New("can't read " + rel)
	}
	s := string(b)
	crlf := strings.Contains(s, "\r\n")
	cur := s
	for i, e := range edits {
		o, n := e.Old, e.New
		if crlf && !strings.Contains(cur, o) { // models usually write \n even for Windows files
			o, n = strings.ReplaceAll(o, "\n", "\r\n"), strings.ReplaceAll(n, "\n", "\r\n")
		}
		cnt := strings.Count(cur, o)
		switch {
		case o == "":
			return "", fmt.Errorf("edit %d has empty old_text", i+1)
		case cnt == 0:
			return "", fmt.Errorf("edit %d: old_text was not found in %s. Read the file again and copy the text exactly. No edits were made", i+1, rel)
		case cnt > 1 && !e.All:
			return "", fmt.Errorf("edit %d: old_text appears %d times in %s. Include more surrounding text, or set replace_all. No edits were made", i+1, cnt, rel)
		}
		if e.All {
			cur = strings.ReplaceAll(cur, o, n)
		} else {
			cur = strings.Replace(cur, o, n, 1)
		}
	}
	if err := os.WriteFile(p, []byte(cur), 0o644); err != nil {
		return "", err
	}
	r, _ := filepath.Rel(root, p)
	return fmt.Sprintf("Made %d edits in %s.", len(edits), filepath.ToSlash(r)) + recordEdit(root, p, true, s, cur), nil
}

func deleteFile(root, rel string) (string, error) {
	root, p, err := wsResolve(root, rel)
	if err != nil {
		return "", err
	}
	if p == root {
		return "", errors.New("the workspace folder itself can't be deleted")
	}
	st, err := os.Stat(p)
	if err != nil {
		return "", errors.New(rel + " doesn't exist")
	}
	if st.IsDir() {
		if l, _ := os.ReadDir(p); len(l) > 0 {
			return "", errors.New(rel + " is a folder with files in it. Delete the files one by one, or ask the user to remove the folder")
		}
		return "Removed the empty folder " + rel + ".", os.Remove(p)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	if len(b) > 2<<20 {
		return "", errors.New(rel + " is larger than 2 MB, so it can't be backed up. Ask the user to delete it")
	}
	note := recordChange(undoRec{Root: root, Path: p, Existed: true, Before: string(b), Kind: "delete"})
	if err := os.Remove(p); err != nil {
		return "", err
	}
	return "Deleted " + rel + "." + note, nil
}

func moveFile(root, from, to string) (string, error) {
	root, src, err := wsResolve(root, from)
	if err != nil {
		return "", err
	}
	_, dst, err := wsResolve(root, to)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(src); err != nil {
		return "", errors.New(from + " doesn't exist")
	}
	if _, err := os.Stat(dst); err == nil {
		return "", errors.New(to + " already exists. Choose another name, or delete it first")
	}
	os.MkdirAll(filepath.Dir(dst), 0o755)
	if err := os.Rename(src, dst); err != nil {
		return "", err
	}
	return "Moved " + from + " to " + to + "." + recordChange(undoRec{Root: root, Path: dst, From: src, Kind: "move"}), nil
}

// viewImage returns an image from the workspace for models that can see.
func viewImage(root, rel string) (string, string, error) {
	_, p, err := wsResolve(root, rel)
	if err != nil {
		return "", "", err
	}
	ext := strings.ToLower(filepath.Ext(p))
	if ext != ".png" && ext != ".jpg" && ext != ".jpeg" && ext != ".webp" && ext != ".gif" && ext != ".bmp" {
		return "", "", errors.New("only PNG, JPEG, WebP, GIF and BMP images can be viewed")
	}
	st, err := os.Stat(p)
	if err != nil {
		return "", "", errors.New(rel + " doesn't exist")
	}
	if st.Size() > 12<<20 {
		return "", "", errors.New("that image is larger than 12 MB")
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", "", err
	}
	return fmt.Sprintf("Here is %s (%d KB).", filepath.ToSlash(rel), st.Size()/1024), base64.StdEncoding.EncodeToString(b), nil
}

// readDocument reads Word, Excel, PowerPoint and similar files from the workspace as text.
func readDocument(root, rel string) (string, error) {
	_, p, err := wsResolve(root, rel)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", errors.New("can't read " + rel)
	}
	t, err := extractText(p, b)
	if err != nil {
		return "", err
	}
	if len(t) > 60000 {
		t = t[:60000] + "\n…[the rest of the document was cut]"
	}
	return t, nil
}

/* ---------- background commands ---------- */

type bgProc struct {
	id, command, root string
	cmd               *exec.Cmd
	out               []byte
	read              int // how much the model has already seen
	done              bool
	exit              string
	started           time.Time
	mu                sync.Mutex
}

func (b *bgProc) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.out = append(b.out, p...)
	if over := len(b.out) - 400000; over > 0 { // keep the newest 400 KB
		b.out = b.out[over:]
		b.read -= over
		if b.read < 0 {
			b.read = 0
		}
	}
	return len(p), nil
}

var (
	bgMu    sync.Mutex
	bgProcs = map[string]*bgProc{}
	bgNext  = 1
)

func shellCmd(ctx context.Context, command string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		return exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", command)
	}
	return exec.CommandContext(ctx, "sh", "-c", command)
}

func startBackground(root, command string) (string, error) {
	root, _, err := wsResolve(root, ".")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(command) == "" {
		return "", errors.New("empty command")
	}
	bgMu.Lock()
	running := 0
	for _, p := range bgProcs {
		if !p.done {
			running++
		}
	}
	if running >= 6 {
		bgMu.Unlock()
		return "", errors.New("6 background commands are already running. Stop one with stop_command first")
	}
	id := fmt.Sprintf("bg%d", bgNext)
	bgNext++
	bgMu.Unlock()
	cmd := shellCmd(context.Background(), command)
	cmd.Dir = root
	hide(cmd)
	p := &bgProc{id: id, command: command, root: root, cmd: cmd, started: time.Now()}
	cmd.Stdout, cmd.Stderr = p, p
	cmd.WaitDelay = 2 * time.Second // don't hang on pipes held open by grandchildren
	if err := cmd.Start(); err != nil {
		return "", err
	}
	bgMu.Lock()
	bgProcs[id] = p
	bgMu.Unlock()
	go func() {
		err := cmd.Wait()
		p.mu.Lock()
		p.done = true
		p.exit = "finished OK"
		if err != nil {
			p.exit = err.Error()
		}
		p.mu.Unlock()
	}()
	time.Sleep(3 * time.Second) // most servers print their address or an error quickly
	out, _ := commandOutput(id, 0)
	return fmt.Sprintf("Started in the background as %s. Use command_output with this id to read new output, and stop_command when done.\n\n", id) + out, nil
}

func commandOutput(id string, wait int) (string, error) {
	bgMu.Lock()
	p := bgProcs[id]
	bgMu.Unlock()
	if p == nil {
		return "", errors.New("no background command with id " + id)
	}
	if wait > 0 {
		if wait > 60 {
			wait = 60
		}
		for i := 0; i < wait*4; i++ {
			p.mu.Lock()
			d := p.done
			p.mu.Unlock()
			if d {
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	nw := string(p.out[p.read:])
	p.read = len(p.out)
	if len(nw) > 20000 {
		nw = "…[earlier output skipped]\n" + nw[len(nw)-20000:]
	}
	status := fmt.Sprintf("[%s: running for %s]", id, time.Since(p.started).Round(time.Second))
	if p.done {
		status = fmt.Sprintf("[%s: %s]", id, p.exit)
	}
	if strings.TrimSpace(nw) == "" {
		nw = "(no new output)"
	}
	return status + "\n" + nw, nil
}

func stopCommand(id string) (string, error) {
	bgMu.Lock()
	p := bgProcs[id]
	bgMu.Unlock()
	if p == nil {
		return "", errors.New("no background command with id " + id)
	}
	p.mu.Lock()
	done := p.done
	p.mu.Unlock()
	if !done {
		killTree(p.cmd)
		for i := 0; i < 20; i++ {
			p.mu.Lock()
			d := p.done
			p.mu.Unlock()
			if d {
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
	}
	out, _ := commandOutput(id, 0)
	return "Stopped " + id + ".\n" + out, nil
}

func listBackground() []map[string]any {
	bgMu.Lock()
	defer bgMu.Unlock()
	var l []map[string]any
	for _, p := range bgProcs {
		p.mu.Lock()
		l = append(l, map[string]any{"id": p.id, "command": p.command, "done": p.done, "exit": p.exit, "since": p.started.Unix()})
		p.mu.Unlock()
	}
	sort.Slice(l, func(i, j int) bool { return l[i]["since"].(int64) > l[j]["since"].(int64) })
	return l
}

func stopAllBackground() {
	bgMu.Lock()
	defer bgMu.Unlock()
	for _, p := range bgProcs {
		if !p.done {
			killTree(p.cmd)
		}
	}
}

/* ---------- opening things on the PC ---------- */

func openOnPC(root, target string) (string, error) {
	target = strings.TrimSpace(target)
	if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
		u, err := url.Parse(target)
		if err != nil || u.Hostname() == "" {
			return "", errors.New("that is not a valid web address")
		}
		target = u.String()
	} else {
		_, p, err := wsResolve(root, target)
		if err != nil {
			return "", errors.New("only web addresses and files in the workspace can be opened")
		}
		if _, err := os.Stat(p); err != nil {
			return "", errors.New(target + " doesn't exist")
		}
		ext := strings.ToLower(filepath.Ext(p))
		for _, bad := range []string{".exe", ".bat", ".cmd", ".com", ".ps1", ".vbs", ".js", ".jse", ".wsf", ".msi", ".scr", ".lnk", ".reg", ".hta", ".cpl", ".jar"} {
			if ext == bad {
				return "", errors.New("programs and scripts can't be opened this way. Use run_command instead")
			}
		}
		target = p
	}
	var c *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		c = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", target)
	case "darwin":
		c = exec.Command("open", target)
	default:
		c = exec.Command("xdg-open", target)
	}
	if err := c.Start(); err != nil {
		return "", errors.New("couldn't open it")
	}
	go c.Wait()
	return "Opened " + target + " on the PC.", nil
}

/* ---------- weather ---------- */

func getWeather(place string) (string, error) {
	place = strings.TrimSpace(place)
	if place == "" {
		return "", errors.New("say which place")
	}
	cl := &http.Client{Timeout: 12 * time.Second}
	get := func(u string, v any) error {
		resp, err := cl.Get(u)
		if err != nil {
			return errors.New("the weather service could not be reached")
		}
		defer resp.Body.Close()
		return json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(v)
	}
	var geo struct {
		Results []struct {
			Name, Country, Admin1, Timezone string
			Latitude, Longitude             float64
		} `json:"results"`
	}
	name := place
	if i := strings.Index(name, ","); i > 0 { // the service matches the town name alone
		name = name[:i]
	}
	if err := get("https://geocoding-api.open-meteo.com/v1/search?count=5&language=en&name="+url.QueryEscape(name), &geo); err != nil {
		return "", err
	}
	if len(geo.Results) == 0 {
		return "", errors.New("couldn't find a place called " + place)
	}
	g := geo.Results[0]
	if rest := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(place, name))); rest != "" { // prefer the region/country given after the comma
		for _, r := range geo.Results {
			if strings.Contains(rest, strings.ToLower(r.Country)) || strings.Contains(rest, strings.ToLower(r.Admin1)) {
				g = r
				break
			}
		}
	}
	var w struct {
		Current map[string]any `json:"current"`
		Units   map[string]any `json:"current_units"`
		Daily   struct {
			Time    []string  `json:"time"`
			Max     []float64 `json:"temperature_2m_max"`
			Min     []float64 `json:"temperature_2m_min"`
			Rain    []float64 `json:"precipitation_probability_max"`
			Code    []int     `json:"weather_code"`
			Wind    []float64 `json:"wind_speed_10m_max"`
			Sunrise []string  `json:"sunrise"`
			Sunset  []string  `json:"sunset"`
		} `json:"daily"`
	}
	u := fmt.Sprintf("https://api.open-meteo.com/v1/forecast?latitude=%.4f&longitude=%.4f&timezone=auto&forecast_days=5&current=temperature_2m,apparent_temperature,relative_humidity_2m,precipitation,weather_code,wind_speed_10m&daily=weather_code,temperature_2m_max,temperature_2m_min,precipitation_probability_max,wind_speed_10m_max,sunrise,sunset", g.Latitude, g.Longitude)
	if err := get(u, &w); err != nil {
		return "", err
	}
	num := func(k string) string {
		if v, ok := w.Current[k].(float64); ok {
			return fmt.Sprintf("%.0f%v", v, w.Units[k])
		}
		return "?"
	}
	code := func(v any) string {
		f, _ := v.(float64)
		return wmo(int(f))
	}
	var sb strings.Builder
	where := strings.Join(nonEmpty(g.Name, g.Admin1, g.Country), ", ")
	fmt.Fprintf(&sb, "Weather for %s (from Open-Meteo):\nNow: %s, %s (feels like %s), humidity %s, wind %s.\n\n", where, code(w.Current["weather_code"]), num("temperature_2m"), num("apparent_temperature"), num("relative_humidity_2m"), num("wind_speed_10m"))
	for i, d := range w.Daily.Time {
		if i >= len(w.Daily.Max) || i >= len(w.Daily.Min) || i >= len(w.Daily.Code) {
			break
		}
		t, _ := time.Parse("2006-01-02", d)
		rain := ""
		if i < len(w.Daily.Rain) {
			rain = fmt.Sprintf(", %.0f%% chance of rain", w.Daily.Rain[i])
		}
		fmt.Fprintf(&sb, "%s: %s, %.0f° to %.0f°C%s\n", t.Format("Mon Jan 2"), wmo(w.Daily.Code[i]), w.Daily.Min[i], w.Daily.Max[i], rain)
	}
	return sb.String(), nil
}

func nonEmpty(s ...string) []string {
	var o []string
	for _, x := range s {
		if x != "" && (len(o) == 0 || o[len(o)-1] != x) {
			o = append(o, x)
		}
	}
	return o
}

func wmo(c int) string {
	switch {
	case c == 0:
		return "clear sky"
	case c <= 2:
		return "partly cloudy"
	case c == 3:
		return "overcast"
	case c == 45 || c == 48:
		return "fog"
	case c >= 51 && c <= 57:
		return "drizzle"
	case c >= 61 && c <= 67:
		return "rain"
	case c >= 71 && c <= 77:
		return "snow"
	case c >= 80 && c <= 82:
		return "rain showers"
	case c == 85 || c == 86:
		return "snow showers"
	case c >= 95:
		return "thunderstorm"
	}
	return "mixed weather"
}
