package main

// Tools that reach beyond the workspace (the screen, any file, any folder, email) plus data
// helpers (regex search, diff, SQLite, image conversion). The PC-wide ones only work after the
// user turns on PC control in Settings, only from the PC itself, and each use is approved in the app.

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

type pcConfig struct {
	Enabled bool `json:"enabled"`
	Email   struct {
		Host string `json:"host"`
		Port int    `json:"port"`
		User string `json:"user"`
		Pass string `json:"pass"`
		From string `json:"from"`
	} `json:"email"`
}

var (
	pcMu      sync.Mutex
	pcCfg     pcConfig
	pcLoaded  bool
	shotScale = 1.0 // screen pixels per screenshot pixel, from the latest capture
	mailTimes []time.Time
)

func pcPath() string { return filepath.Join(dataDir(), "pc.json") }

func pcLoad() pcConfig {
	pcMu.Lock()
	defer pcMu.Unlock()
	if !pcLoaded {
		if b, err := os.ReadFile(pcPath()); err == nil {
			json.Unmarshal(b, &pcCfg)
		}
		pcLoaded = true
	}
	return pcCfg
}

func pcSave(c pcConfig) {
	pcMu.Lock()
	defer pcMu.Unlock()
	pcCfg, pcLoaded = c, true
	if b, err := json.Marshal(c); err == nil {
		os.MkdirAll(dataDir(), 0o755)
		os.WriteFile(pcPath(), b, 0o600)
	}
}

// pcSettingsHandler reads and changes PC control and email settings. Local only; the password is never sent back.
func pcSettingsHandler(w http.ResponseWriter, r *http.Request) {
	c := pcLoad()
	if r.Method == http.MethodPost {
		var req struct {
			Enabled *bool `json:"enabled"`
			Email   *struct {
				Host, User, From string
				Port             int
				Pass             *string
			} `json:"email"`
		}
		json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&req)
		if req.Enabled != nil {
			c.Enabled = *req.Enabled
		}
		if e := req.Email; e != nil {
			c.Email.Host, c.Email.User, c.Email.From, c.Email.Port = strings.TrimSpace(e.Host), strings.TrimSpace(e.User), strings.TrimSpace(e.From), e.Port
			if e.Pass != nil {
				c.Email.Pass = *e.Pass
			}
		}
		pcSave(c)
	}
	writeJSON(w, map[string]any{"enabled": c.Enabled, "supported": pcSupported || os.Getenv("JAI_FAKE_PC") != "", "email": map[string]any{"host": c.Email.Host, "port": c.Email.Port, "user": c.Email.User, "from": c.Email.From, "hasPass": c.Email.Pass != ""}})
}

// Places that hold sign-ins and keys stay off limits even with PC control on.
var secretPath = regexp.MustCompile(`(?i)([\\/]\.(ssh|aws|gnupg|kube|docker|azure)([\\/]|$))|([\\/]J\.AI[\\/](remote|pc|mcp)\.json$)|(Login Data|Cookies|Web Data|Local State|key[34]\.db|logins\.json|\.kdbx|wallet\.dat|id_rsa|id_ed25519|\.pem|\.pfx|\.p12|\.env(\.|$)|credentials(\.|$)|NTUSER\.DAT|[\\/]config[\\/]SAM$)`)

var systemPath = regexp.MustCompile(`(?i)^[a-z]:[\\/](windows|program files( \(x86\))?|programdata)([\\/]|$)|^/(bin|sbin|usr|etc|boot|sys|proc|dev|lib)(/|$)`)

func pcResolve(p string) (root, abs string, err error) {
	p = strings.TrimSpace(p)
	if strings.HasPrefix(p, "~") {
		h, _ := os.UserHomeDir()
		p = filepath.Join(h, p[1:])
	}
	if !filepath.IsAbs(p) {
		return "", "", errors.New("give the full path, for example C:\\Users\\name\\Documents\\notes.txt")
	}
	abs = filepath.Clean(p)
	if secretPath.MatchString(abs) {
		return "", "", errors.New("that file holds sign-ins or keys, so J.AI won't open it")
	}
	root = filepath.VolumeName(abs) + string(filepath.Separator)
	return root, abs, nil
}

func pcFile(action, path, content string) (string, error) {
	root, abs, err := pcResolve(path)
	if err != nil {
		return "", err
	}
	switch action {
	case "read":
		st, err := os.Stat(abs)
		if err != nil {
			return "", errors.New("that file doesn't exist")
		}
		if st.IsDir() {
			return "", errors.New("that is a folder. Use action list")
		}
		if st.Size() > 60<<20 {
			return "", errors.New("that file is larger than 60 MB")
		}
		b, err := os.ReadFile(abs)
		if err != nil {
			return "", err
		}
		t, err := extractText(abs, b)
		if err != nil {
			return "", err
		}
		if len(t) > 60000 {
			t = t[:60000] + "\n…[the rest was cut; this file is long]"
		}
		return t, nil
	case "list":
		entries, err := os.ReadDir(abs)
		if err != nil {
			return "", errors.New("that folder can't be read")
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "%s (%d items):\n", abs, len(entries))
		for i, e := range entries {
			if i == 400 {
				sb.WriteString("… more not shown\n")
				break
			}
			if e.IsDir() {
				sb.WriteString(e.Name() + string(filepath.Separator) + "\n")
			} else if info, err := e.Info(); err == nil {
				fmt.Fprintf(&sb, "%s  (%d KB)\n", e.Name(), (info.Size()+1023)/1024)
			}
		}
		return sb.String(), nil
	case "write":
		if systemPath.MatchString(abs) {
			return "", errors.New("system folders can't be written to")
		}
		if len(content) > 2<<20 {
			return "", errors.New("that is too much to write at once (2 MB at most)")
		}
		old, rerr := os.ReadFile(abs)
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			return "", err
		}
		return fmt.Sprintf("Wrote %s (%d bytes).", abs, len(content)) + recordEdit(root, abs, rerr == nil, string(old), content), nil
	}
	return "", errors.New("action must be read, list or write")
}

func pcCommand(ctx context.Context, command, dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		dir, _ = os.UserHomeDir()
	}
	_, abs, err := pcResolve(dir)
	if err != nil {
		return "", err
	}
	if st, err := os.Stat(abs); err != nil || !st.IsDir() {
		return "", errors.New("that folder doesn't exist")
	}
	return wsTool(ctx, "run_command", abs, ".", "", "", "", "", command, 0, 0)
}

func scaleImage(src image.Image, maxW, maxH int) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	f := 1.0
	if maxW > 0 && float64(w)/float64(maxW) > f {
		f = float64(w) / float64(maxW)
	}
	if maxH > 0 && float64(h)/float64(maxH) > f {
		f = float64(h) / float64(maxH)
	}
	nw, nh := int(float64(w)/f), int(float64(h)/f)
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	rgba, ok := src.(*image.RGBA)
	if !ok {
		rgba = image.NewRGBA(b)
		draw.Draw(rgba, b, src, b.Min, draw.Src)
	}
	if f == 1 {
		return rgba
	}
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	for y := 0; y < nh; y++ { // box filter: average the source pixels behind each new pixel
		y0, y1 := int(float64(y)*f), int(float64(y+1)*f)
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for x := 0; x < nw; x++ {
			x0, x1 := int(float64(x)*f), int(float64(x+1)*f)
			if x1 <= x0 {
				x1 = x0 + 1
			}
			var r, g, bl, n uint32
			for yy := y0; yy < y1 && yy < h; yy++ {
				for xx := x0; xx < x1 && xx < w; xx++ {
					i := rgba.PixOffset(b.Min.X+xx, b.Min.Y+yy)
					r += uint32(rgba.Pix[i])
					g += uint32(rgba.Pix[i+1])
					bl += uint32(rgba.Pix[i+2])
					n++
				}
			}
			if n > 0 {
				i := dst.PixOffset(x, y)
				dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = uint8(r/n), uint8(g/n), uint8(bl/n), 255
			}
		}
	}
	return dst
}

func pcScreenshot() (string, string, error) {
	img, err := captureScreen()
	if err != nil {
		return "", "", err
	}
	w := img.Bounds().Dx()
	small := scaleImage(img, 1568, 0)
	pcMu.Lock()
	shotScale = float64(w) / float64(small.Bounds().Dx())
	pcMu.Unlock()
	var buf bytes.Buffer
	jpeg.Encode(&buf, small, &jpeg.Options{Quality: 72})
	text := fmt.Sprintf("Screenshot of the PC screen, %d×%d. Give pc_click coordinates as x,y in this picture.\nOpen windows:\n- %s", small.Bounds().Dx(), small.Bounds().Dy(), strings.Join(openWindows(), "\n- "))
	return text, base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

func toScreen(x, y int) (int, int) {
	pcMu.Lock()
	defer pcMu.Unlock()
	return int(float64(x) * shotScale), int(float64(y) * shotScale)
}

/* ---------- regex search, diff ---------- */

func grepFiles(root, pattern, glob string, context int, ignoreCase bool) (string, error) {
	root, base, err := wsResolve(root, ".")
	if err != nil {
		return "", err
	}
	if ignoreCase {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "", errors.New("that is not a valid regular expression: " + err.Error())
	}
	var only *regexp.Regexp
	if strings.TrimSpace(glob) != "" {
		if only, err = globRe(glob); err != nil {
			return "", errors.New("bad file pattern")
		}
	}
	if context < 0 {
		context = 0
	}
	if context > 5 {
		context = 5
	}
	var sb strings.Builder
	hits, files := 0, 0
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
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if st.Size() > 2<<20 || (only != nil && !only.MatchString(rel)) {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil || bytes.IndexByte(b[:min(len(b), 4000)], 0) >= 0 {
			return nil
		}
		lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
		last, first := -1, true
		for i, l := range lines {
			if !re.MatchString(l) {
				continue
			}
			if first {
				files++
				first = false
			}
			hits++
			from, to := max(i-context, last+1), min(i+context, len(lines)-1)
			if context > 0 && from > last+1 && last >= 0 {
				sb.WriteString("  --\n")
			}
			for j := from; j <= to; j++ {
				mark := ":"
				if j != i {
					mark = "-"
				}
				t := lines[j]
				if len(t) > 300 {
					t = t[:300] + "…"
				}
				fmt.Fprintf(&sb, "%s%s%d%s %s\n", rel, mark, j+1, mark, t)
			}
			last = to
			if hits >= 200 || sb.Len() > 40000 {
				return io.EOF
			}
		}
		return nil
	})
	if hits == 0 {
		return "No matches for " + pattern + ".", nil
	}
	head := fmt.Sprintf("%d matches in %d files", hits, files)
	if hits >= 200 || sb.Len() > 40000 {
		head += " (stopped early; narrow the pattern or the files)"
	}
	return head + ":\n" + sb.String(), nil
}

func diffFiles(root, a, b, textB string) (string, error) {
	_, pa, err := wsResolve(root, a)
	if err != nil {
		return "", err
	}
	ba, err := os.ReadFile(pa)
	if err != nil {
		return "", errors.New("can't read " + a)
	}
	other, name := textB, "the given text"
	if strings.TrimSpace(b) != "" {
		_, pb, err := wsResolve(root, b)
		if err != nil {
			return "", err
		}
		bb, err := os.ReadFile(pb)
		if err != nil {
			return "", errors.New("can't read " + b)
		}
		other, name = string(bb), b
	}
	if len(ba) > 2<<20 || len(other) > 2<<20 {
		return "", errors.New("those files are too large to compare (2 MB at most)")
	}
	return fmt.Sprintf("Changes from %s to %s. Lines with - are only in the first, + only in the second.\n", a, name) + lineDiff(string(ba), other, 300), nil
}

/* ---------- SQLite, through the PC's Python ---------- */

func sqlQuery(ctx context.Context, root, dbPath, query string, write bool) (string, error) {
	_, p, err := wsResolve(root, dbPath)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(p); err != nil && !write {
		return "", errors.New(dbPath + " doesn't exist")
	}
	args, _ := json.Marshal(map[string]any{"db": p, "q": query, "write": write})
	code := `import sqlite3, json, sys, pathlib
a = json.loads(` + fmt.Sprintf("%q", string(args)) + `)
uri = pathlib.Path(a["db"]).as_uri() + ("" if a["write"] else "?mode=ro")
con = sqlite3.connect(uri, uri=True)
try:
    cur = con.execute(a["q"])
    if cur.description:
        cols = [d[0] for d in cur.description]
        rows = cur.fetchmany(201)
        print(" | ".join(cols))
        for r in rows[:200]:
            print(" | ".join("" if v is None else str(v)[:200] for v in r))
        print("(%d row%s%s)" % (min(len(rows), 200), "" if len(rows) == 1 else "s", ", more not shown" if len(rows) > 200 else ""))
    else:
        con.commit()
        print("Done. %d row(s) changed." % cur.rowcount)
except Exception as e:
    print("SQL error:", e)
finally:
    con.close()
`
	return runPython(ctx, code)
}

/* ---------- image conversion ---------- */

func convertImage(root, src, dst string, width, height int) (string, error) {
	_, ps, err := wsResolve(root, src)
	if err != nil {
		return "", err
	}
	_, pd, err := wsResolve(root, dst)
	if err != nil {
		return "", err
	}
	f, err := os.Open(ps)
	if err != nil {
		return "", errors.New("can't read " + src)
	}
	defer f.Close()
	if st, _ := f.Stat(); st != nil && st.Size() > 40<<20 {
		return "", errors.New("that image is larger than 40 MB")
	}
	img, _, err := image.Decode(f)
	if err != nil {
		return "", errors.New("only PNG, JPEG and GIF images can be read")
	}
	out := scaleImage(img, width, height)
	if _, err := os.Stat(pd); err == nil && pd != ps {
		return "", errors.New(dst + " already exists. Choose another name")
	}
	var buf bytes.Buffer
	switch strings.ToLower(filepath.Ext(pd)) {
	case ".jpg", ".jpeg":
		err = jpeg.Encode(&buf, out, &jpeg.Options{Quality: 88})
	case ".png":
		err = png.Encode(&buf, out)
	default:
		return "", errors.New("the new file must end in .png or .jpg")
	}
	if err != nil {
		return "", err
	}
	os.MkdirAll(filepath.Dir(pd), 0o755)
	if err := os.WriteFile(pd, buf.Bytes(), 0o644); err != nil {
		return "", err
	}
	return fmt.Sprintf("Saved %s (%d×%d, %d KB).", dst, out.Bounds().Dx(), out.Bounds().Dy(), buf.Len()/1024), nil
}

/* ---------- email ---------- */

func sendEmail(to, subject, body string) (string, error) {
	c := pcLoad().Email
	if c.Host == "" || c.User == "" || c.Pass == "" {
		return "", errors.New("email isn't set up yet. The user adds their mail server in Settings → Tools")
	}
	addr, err := mail.ParseAddress(strings.TrimSpace(to))
	if err != nil {
		return "", errors.New("that is not a valid email address")
	}
	if strings.ContainsAny(subject, "\r\n") {
		return "", errors.New("the subject can't contain line breaks")
	}
	pcMu.Lock()
	keep := mailTimes[:0]
	for _, t := range mailTimes {
		if time.Since(t) < time.Hour {
			keep = append(keep, t)
		}
	}
	mailTimes = keep
	if len(mailTimes) >= 10 {
		pcMu.Unlock()
		return "", errors.New("the limit of 10 emails an hour was reached")
	}
	mailTimes = append(mailTimes, time.Now())
	pcMu.Unlock()
	from := c.From
	if from == "" {
		from = c.User
	}
	port := c.Port
	if port == 0 {
		port = 587
	}
	msg := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n%s\r\n", from, addr.Address, subject, time.Now().Format(time.RFC1123Z), strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\n", "\r\n"))
	hostPort := net.JoinHostPort(c.Host, fmt.Sprint(port))
	auth := smtp.PlainAuth("", c.User, c.Pass, c.Host)
	if port == 465 { // TLS from the first byte
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 15 * time.Second}, "tcp", hostPort, &tls.Config{ServerName: c.Host})
		if err != nil {
			return "", errors.New("couldn't reach the mail server")
		}
		cl, err := smtp.NewClient(conn, c.Host)
		if err != nil {
			return "", err
		}
		defer cl.Close()
		if err = cl.Auth(auth); err == nil {
			if err = cl.Mail(from); err == nil {
				if err = cl.Rcpt(addr.Address); err == nil {
					var wc io.WriteCloser
					if wc, err = cl.Data(); err == nil {
						wc.Write([]byte(msg))
						err = wc.Close()
					}
				}
			}
		}
		if err != nil {
			return "", errors.New("the mail server refused it: " + err.Error())
		}
		cl.Quit()
	} else if err := smtp.SendMail(hostPort, auth, from, []string{addr.Address}, []byte(msg)); err != nil { // STARTTLS; Go refuses to send the password without encryption
		return "", errors.New("the email could not be sent: " + err.Error())
	}
	return "Email sent to " + addr.Address + ".", nil
}

// pcTool runs the PC-wide tools. It reports handled=false for names it does not know.
func pcTool(ctx context.Context, name string, a pcArgs) (text, img string, handled bool, err error) {
	switch name {
	case "screenshot", "pc_click", "pc_type", "pc_key", "pc_scroll", "pc_file", "pc_command", "clipboard", "notify", "send_email", "open_app", "pc_windows", "pc_read", "pc_act":
	default:
		return "", "", false, nil
	}
	if !pcLoad().Enabled && name != "notify" {
		return "", "", true, errors.New("PC control is turned off. The user can turn it on in Settings → Tools")
	}
	if runtime.GOOS != "windows" && os.Getenv("JAI_FAKE_PC") == "" && name != "pc_file" && name != "pc_command" && name != "send_email" {
		return "", "", true, errNoPCMsg
	}
	switch name {
	case "screenshot":
		text, img, err = pcScreenshot()
	case "pc_click":
		x, y := toScreen(a.X, a.Y)
		if err = pcClick(x, y, a.Button, a.Double); err == nil {
			text = fmt.Sprintf("Clicked at %d,%d. Take a screenshot to see the result.", a.X, a.Y)
			if a.Button == "move" {
				text = "Moved the pointer."
			}
		}
	case "pc_scroll":
		pcScroll(a.Amount)
		text = "Scrolled."
	case "pc_type":
		if len(a.Text) > 4000 {
			err = errors.New("that is too much text to type at once (4,000 characters at most)")
		} else if err = pcType(a.Text); err == nil {
			text = fmt.Sprintf("Typed %d characters into the active window.", len([]rune(a.Text)))
		}
	case "pc_key":
		if err = pcKey(a.Keys); err == nil {
			text = "Pressed " + a.Keys + "."
		}
	case "pc_file":
		text, err = pcFile(a.Action, a.Path, a.Content)
	case "pc_command":
		text, err = pcCommand(ctx, a.Command, a.Path)
	case "clipboard":
		if a.Action == "write" {
			if err = clipWrite(a.Text); err == nil {
				text = "Copied to the clipboard."
			}
		} else if text, err = clipRead(); err == nil {
			if len(text) > 20000 {
				text = text[:20000] + "\n…[cut]"
			}
			if text == "" {
				text = "(the clipboard has no text)"
			}
		}
	case "notify":
		if err = pcNotify(a.Title, a.Text); err == nil {
			text = "Notification shown."
		}
	case "send_email":
		text, err = sendEmail(a.To, a.Subject, a.Text)
	case "open_app":
		text, err = openApp(a.Name)
	case "pc_windows":
		text, err = pcWindows(a.Action, a.Window)
	case "pc_read":
		text, err = pcRead(a.Window)
	case "pc_act":
		text, err = pcAct(a.Element, a.Action, a.Text, a.Submit)
	}
	return text, img, true, err
}

var errNoPCMsg = errors.New("PC control works on Windows only")

type pcArgs struct {
	X, Y, Amount                                       int
	Double                                             bool
	Button, Text, Keys, Action, Path, Content, Command string
	Title, To, Subject                                 string
	Name, Window                                       string
	Element                                            int
	Submit                                             bool
}

/* ---------- Wikipedia, system facts, downloads ---------- */

func wikipedia(topic string) (string, error) {
	topic = strings.TrimSpace(topic)
	if topic == "" {
		return "", errors.New("say which topic")
	}
	cl := &http.Client{Timeout: 12 * time.Second}
	get := func(u string, v any) error {
		req, _ := http.NewRequest("GET", u, nil)
		req.Header.Set("User-Agent", "J.AI/"+appVersion+" (local assistant)")
		resp, err := cl.Do(req)
		if err != nil {
			return errors.New("Wikipedia could not be reached")
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return fmt.Errorf("status %d", resp.StatusCode)
		}
		return json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(v)
	}
	var s struct {
		Query struct {
			Search []struct{ Title string } `json:"search"`
		} `json:"query"`
	}
	if err := get("https://en.wikipedia.org/w/api.php?action=query&list=search&format=json&srlimit=3&srsearch="+urlEscape(topic), &s); err != nil {
		return "", errors.New("Wikipedia could not be reached")
	}
	if len(s.Query.Search) == 0 {
		return "Wikipedia has no article about " + topic + ".", nil
	}
	title := s.Query.Search[0].Title
	var e struct {
		Query struct {
			Pages map[string]struct{ Extract string } `json:"pages"`
		} `json:"query"`
	}
	if err := get("https://en.wikipedia.org/w/api.php?action=query&prop=extracts&explaintext=1&exintro=1&redirects=1&format=json&titles="+urlEscape(title), &e); err != nil {
		return "", errors.New("Wikipedia could not be reached")
	}
	text := ""
	for _, p := range e.Query.Pages {
		text = p.Extract
	}
	if len(text) > 3500 {
		text = text[:3500] + "…"
	}
	other := ""
	if len(s.Query.Search) > 1 {
		var o []string
		for _, x := range s.Query.Search[1:] {
			o = append(o, x.Title)
		}
		other = "\nOther matches: " + strings.Join(o, ", ")
	}
	return fmt.Sprintf("%s (Wikipedia)\nhttps://en.wikipedia.org/wiki/%s\n\n%s%s", title, strings.ReplaceAll(title, " ", "_"), strings.TrimSpace(text), other), nil
}

func urlEscape(s string) string {
	var sb strings.Builder
	for _, b := range []byte(s) {
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_' || b == '.' {
			sb.WriteByte(b)
		} else {
			fmt.Fprintf(&sb, "%%%02X", b)
		}
	}
	return sb.String()
}

func systemInfo() (string, error) {
	var sb strings.Builder
	fmt.Fprintf(&sb, "System: %s, %d processor threads\n", runtime.GOOS, runtime.NumCPU())
	if runtime.GOOS == "windows" {
		out, err := runShell(`$os=Get-CimInstance Win32_OperatingSystem; $cpu=(Get-CimInstance Win32_Processor | Measure-Object -Property LoadPercentage -Average).Average; "Processor: $((Get-CimInstance Win32_Processor | Select-Object -First 1).Name), load $cpu%"; "Memory: $([math]::Round(($os.TotalVisibleMemorySize-$os.FreePhysicalMemory)/1MB,1)) GB used of $([math]::Round($os.TotalVisibleMemorySize/1MB,1)) GB"; Get-CimInstance Win32_LogicalDisk -Filter "DriveType=3" | ForEach-Object { "Disk $($_.DeviceID) $([math]::Round($_.FreeSpace/1GB,1)) GB free of $([math]::Round($_.Size/1GB,1)) GB" }; "Busiest programs by memory:"; Get-Process | Sort-Object WorkingSet64 -Descending | Select-Object -First 8 | ForEach-Object { "  $($_.ProcessName): $([math]::Round($_.WorkingSet64/1MB)) MB" }`, 20*time.Second)
		if err == nil {
			sb.WriteString(out + "\n")
		}
	} else {
		if out, err := runShell("free -h | sed -n 2p; df -h / | tail -1; uptime", 10*time.Second); err == nil {
			sb.WriteString(out + "\n")
		}
	}
	if out, err := runShell("nvidia-smi --query-gpu=name,utilization.gpu,memory.used,memory.total,temperature.gpu --format=csv,noheader", 8*time.Second); err == nil && strings.TrimSpace(out) != "" {
		sb.WriteString("Graphics card (name, load, memory used, total, temperature): " + strings.TrimSpace(out) + "\n")
	}
	return sb.String(), nil
}

func runShell(command string, timeout time.Duration) (string, error) {
	ctx, cancel := contextWithTimeout(timeout)
	defer cancel()
	c := shellCmd(ctx, command)
	hide(c)
	b, err := c.Output()
	return strings.TrimSpace(strings.ReplaceAll(string(b), "\r\n", "\n")), err
}

func downloadFile(root, rawURL, rel string) (string, error) {
	_, p, err := wsResolve(root, rel)
	if err != nil {
		return "", err
	}
	u, err := allowedURL(rawURL)
	if err != nil {
		return "", err
	}
	ext := strings.ToLower(filepath.Ext(p))
	for _, bad := range []string{".exe", ".bat", ".cmd", ".com", ".ps1", ".vbs", ".msi", ".scr", ".lnk", ".reg", ".hta", ".dll", ".jar"} {
		if ext == bad {
			return "", errors.New("programs and scripts can't be downloaded this way")
		}
	}
	if _, err := os.Stat(p); err == nil {
		return "", errors.New(rel + " already exists. Choose another name")
	}
	req, _ := http.NewRequest("GET", u, nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 J.AI/"+appVersion)
	resp, err := (&http.Client{Timeout: 5 * time.Minute, Transport: outTransport, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if blockedHost(r.URL.Hostname()) || len(via) > 5 {
			return errors.New("redirect not allowed")
		}
		return nil
	}}).Do(req)
	if err != nil {
		return "", errors.New("the download failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("the server answered %d", resp.StatusCode)
	}
	os.MkdirAll(filepath.Dir(p), 0o755)
	f, err := os.Create(p + ".part")
	if err != nil {
		return "", err
	}
	n, err := io.Copy(f, io.LimitReader(resp.Body, 500<<20+1))
	f.Close()
	if err != nil || n > 500<<20 {
		os.Remove(p + ".part")
		return "", errors.New("the download failed or is larger than 500 MB")
	}
	if err := os.Rename(p+".part", p); err != nil {
		return "", err
	}
	return fmt.Sprintf("Saved %s (%d KB, %s).", rel, n/1024, resp.Header.Get("Content-Type")), nil
}

func contextWithTimeout(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}
