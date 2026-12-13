package main

// Updates: checks the project's GitHub Releases for a newer version, downloads
// J.AI-Setup.exe, verifies it against the release's SHA256SUMS.txt and runs it silently
// (it closes J.AI, replaces it and starts it again).
//
// On launch J.AI checks first and, when a newer release exists, installs it before the
// app can be used (the window shows "Updating J.AI"). A copy left running in the tray
// updates itself the same way once nobody has used it for a while. A GitHub token is
// only needed while the repository is private.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const updateRepo = "imintox/J.AI"

type relInfo struct {
	Tag    string `json:"tag_name"`
	URL    string `json:"html_url"`
	Assets []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
		API  string `json:"url"` // used with a token (private repository)
	} `json:"assets"`
}

var (
	updMu   sync.Mutex
	updRel  *relInfo
	updErr  string
	updAt   time.Time
	updBusy bool
)

func updateAPI() string {
	if e := os.Getenv("JAI_UPDATE_API"); e != "" {
		return e
	}
	return "https://api.github.com/repos/" + updateRepo + "/releases/latest"
}

func verNums(v string) [3]int {
	var n [3]int
	fmt.Sscanf(strings.TrimPrefix(strings.TrimSpace(v), "v"), "%d.%d.%d", &n[0], &n[1], &n[2])
	return n
}

func newer(latest, current string) bool {
	a, b := verNums(latest), verNums(current)
	for i := 0; i < 3; i++ {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return false
}

func fetchRelease(force bool) (*relInfo, string) {
	updMu.Lock()
	defer updMu.Unlock()
	if !force && time.Since(updAt) < time.Hour {
		return updRel, updErr
	}
	updAt = time.Now()
	updRel, updErr = nil, ""
	req, _ := http.NewRequest("GET", updateAPI(), nil)
	req.Header.Set("User-Agent", "J.AI/"+appVersion)
	req.Header.Set("Accept", "application/vnd.github+json")
	if t := updToken(); t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	resp, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
	if err != nil {
		updErr = "Couldn't reach GitHub."
		return nil, updErr
	}
	defer resp.Body.Close()
	if resp.StatusCode == 404 {
		updErr = "No release found yet."
		if updToken() == "" {
			updErr = "No release found. If the J.AI repository is private, add a GitHub token below so J.AI can see its releases."
		}
		return nil, updErr
	}
	if resp.StatusCode == 401 {
		updErr = "GitHub refused the token. Make a new one with read access to the J.AI repository."
		return nil, updErr
	}
	if resp.StatusCode != 200 {
		updErr = fmt.Sprintf("GitHub returned HTTP %d.", resp.StatusCode)
		return nil, updErr
	}
	var r relInfo
	if json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&r) != nil || r.Tag == "" {
		updErr = "Couldn't read the release information."
		return nil, updErr
	}
	updRel = &r
	return updRel, ""
}

// asset returns the download address of a release file: the API address when a token
// is set (private repository), otherwise the public download link.
func (r *relInfo) asset(name string) string {
	for _, a := range r.Assets {
		if a.Name == name {
			if updToken() != "" && a.API != "" {
				return a.API
			}
			return a.URL
		}
	}
	return ""
}

// progress of the download that is running now (shown in the window)
var dlGot, dlTotal atomic.Int64

type countW struct{ w io.Writer }

func (c countW) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	dlGot.Add(int64(n))
	return n, err
}

func download(u, dst string, limit int64, track bool) error {
	okURL := strings.HasPrefix(u, "https://github.com/"+updateRepo+"/releases/download/") ||
		strings.HasPrefix(u, "https://api.github.com/repos/"+updateRepo+"/releases/assets/")
	if os.Getenv("JAI_UPDATE_API") == "" && !okURL {
		return errors.New("unexpected download address")
	}
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "J.AI/"+appVersion)
	if strings.HasPrefix(u, "https://api.github.com/") {
		req.Header.Set("Accept", "application/octet-stream")
		if t := updToken(); t != "" {
			req.Header.Set("Authorization", "Bearer "+t) // Go drops it when GitHub redirects to its file host
		}
	}
	resp, err := (&http.Client{Timeout: 10 * time.Minute}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("download failed (HTTP %d)", resp.StatusCode)
	}
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer f.Close()
	var w io.Writer = f
	if track {
		dlGot.Store(0)
		dlTotal.Store(resp.ContentLength)
		w = countW{f}
	}
	_, err = io.Copy(w, io.LimitReader(resp.Body, limit))
	return err
}

func installUpdate(r *relInfo, background bool) error {
	setupURL, sumsURL := r.asset("J.AI-Setup.exe"), r.asset("SHA256SUMS.txt")
	if setupURL == "" || sumsURL == "" {
		return errors.New("this release has no installer attached")
	}
	dir, err := os.MkdirTemp("", "jai-update-")
	if err != nil {
		return err
	}
	setup, sums := filepath.Join(dir, "J.AI-Setup.exe"), filepath.Join(dir, "SHA256SUMS.txt")
	if err := download(sumsURL, sums, 1<<20, false); err != nil {
		os.RemoveAll(dir)
		return err
	}
	if err := download(setupURL, setup, 200<<20, true); err != nil {
		os.RemoveAll(dir)
		return err
	}
	want := ""
	b, _ := os.ReadFile(sums)
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == "J.AI-Setup.exe" {
			want = strings.ToLower(f[0])
		}
	}
	f, err := os.Open(setup)
	if err != nil {
		return err
	}
	h := sha256.New()
	io.Copy(h, f)
	f.Close()
	if want == "" || hex.EncodeToString(h.Sum(nil)) != want {
		os.RemoveAll(dir)
		return errors.New("the download didn't match its checksum, so it was not installed")
	}
	flushState()
	args := []string{"/silent"}
	if background {
		args = append(args, "/background") // reopen in the tray, not as a window
	}
	if err := exec.Command(setup, args...).Start(); err != nil {
		os.RemoveAll(dir)
		return errors.New("couldn't start the installer: " + err.Error())
	}
	return nil
}

func updateHandler(w http.ResponseWriter, r *http.Request, remote bool) {
	if r.URL.Query().Get("auto") == "1" { // the window asks whether a launch update is running
		writeJSON(w, autoSnapshot())
		return
	}
	if r.Method == http.MethodPost && r.URL.Query().Get("prefs") == "1" {
		if remote {
			writeJSON(w, map[string]any{"error": "Update settings can only be changed on the PC."})
			return
		}
		var req struct {
			Auto  *bool   `json:"auto"`
			Token *string `json:"token"`
		}
		json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
		prefMu.Lock()
		if req.Auto != nil {
			upPrefs.Manual = !*req.Auto
		}
		if req.Token != nil {
			upPrefs.Token = strings.TrimSpace(*req.Token)
		}
		saveUpdPrefsLocked()
		prefMu.Unlock()
	}
	isPrefs := r.URL.Query().Get("prefs") == "1"
	rel, msg := fetchRelease(r.URL.Query().Get("force") == "1" || isPrefs)
	prefMu.Lock()
	auto, hasToken := !upPrefs.Manual, upPrefs.Token != ""
	prefMu.Unlock()
	out := map[string]any{"current": appVersion, "canInstall": uninstallerPath() != "", "url": "https://github.com/" + updateRepo + "/releases/latest",
		"auto": auto, "hasToken": hasToken}
	if rel != nil {
		out["latest"] = strings.TrimPrefix(rel.Tag, "v")
		out["available"] = newer(rel.Tag, appVersion)
		if rel.URL != "" {
			out["url"] = rel.URL
		}
	} else {
		out["note"] = msg
	}
	if r.Method == http.MethodPost && !isPrefs {
		if remote {
			out["error"] = "Updates can only be installed on the PC."
		} else if rel == nil || !newer(rel.Tag, appVersion) {
			out["error"] = "There is no newer version to install."
		} else {
			updMu.Lock()
			busy := updBusy
			updBusy = true
			updMu.Unlock()
			if busy {
				out["error"] = "An update is already downloading."
			} else {
				if err := installUpdate(rel, false); err != nil {
					out["error"] = err.Error()
				} else {
					out["ok"] = true
				}
				updMu.Lock()
				updBusy = false
				updMu.Unlock()
			}
		}
	}
	writeJSON(w, out)
}

/* ---------- settings: automatic updates and the GitHub token ---------- */

type updPrefsT struct {
	Manual  bool   `json:"manual,omitempty"` // off = update automatically (the default)
	Token   string `json:"token,omitempty"`  // only for a private repository
	Tried   string `json:"tried,omitempty"`  // last release installed automatically
	TriedAt int64  `json:"triedAt,omitempty"`
}

var (
	prefMu  sync.Mutex
	upPrefs updPrefsT
)

func updPrefsPath() string { return filepath.Join(dataDir(), "update.json") }

func loadUpdPrefs() {
	if b, err := os.ReadFile(updPrefsPath()); err == nil {
		prefMu.Lock()
		json.Unmarshal(b, &upPrefs)
		prefMu.Unlock()
	}
}

func saveUpdPrefsLocked() {
	b, _ := json.MarshalIndent(upPrefs, "", "  ")
	os.MkdirAll(dataDir(), 0o700)
	tmp := updPrefsPath() + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		os.Rename(tmp, updPrefsPath())
	}
}

func updToken() string {
	if t := os.Getenv("JAI_GITHUB_TOKEN"); t != "" {
		return t
	}
	prefMu.Lock()
	defer prefMu.Unlock()
	return upPrefs.Token
}

/* ---------- automatic updates ---------- */

// autoState is what the window shows while J.AI starts: "checking", then either
// "idle" (carry on) or "downloading" and "installing" (the installer restarts J.AI).
var autoState, autoVer atomic.Value

func init() { autoState.Store("idle"); autoVer.Store("") }

func autoSnapshot() map[string]any {
	return map[string]any{"state": autoState.Load(), "version": autoVer.Load(), "got": dlGot.Load(), "total": dlTotal.Load()}
}

// canAutoUpdate: installed with the installer, not turned off, not disabled for testing.
func canAutoUpdate() bool {
	if uninstallerPath() == "" || os.Getenv("JAI_NO_UPDATE") != "" {
		return false
	}
	prefMu.Lock()
	defer prefMu.Unlock()
	return !upPrefs.Manual
}

// startAutoUpdate runs on launch. It returns at once; the window waits on autoState.
func startAutoUpdate(background bool) {
	if !canAutoUpdate() {
		return
	}
	autoState.Store("checking")
	go func() {
		if !applyUpdate(background) {
			autoState.Store("idle")
		}
	}()
}

// applyUpdate installs a newer release if there is one. It returns true when the
// installer has been started (it closes this copy of J.AI and opens the new one).
func applyUpdate(background bool) bool {
	rel, _ := fetchRelease(true)
	if rel == nil || !newer(rel.Tag, appVersion) {
		return false
	}
	prefMu.Lock()
	// The same release was installed in the last 6 hours, yet this copy is still older:
	// the release is mislabelled. Don't reinstall it in a loop; the button still works.
	loop := upPrefs.Tried == rel.Tag && time.Now().Unix()-upPrefs.TriedAt < 6*3600
	if !loop {
		upPrefs.Tried, upPrefs.TriedAt = rel.Tag, time.Now().Unix()
		saveUpdPrefsLocked()
	}
	prefMu.Unlock()
	if loop {
		return false
	}
	updMu.Lock()
	busy := updBusy
	updBusy = true
	updMu.Unlock()
	if busy {
		return false
	}
	defer func() { updMu.Lock(); updBusy = false; updMu.Unlock() }()
	autoVer.Store(strings.TrimPrefix(rel.Tag, "v"))
	autoState.Store("downloading")
	if err := installUpdate(rel, background); err != nil {
		return false
	}
	autoState.Store("installing")
	return true
}

// lastRemote: when a paired phone or an API client last used J.AI.
var lastRemote atomic.Int64

// idleUpdate keeps a copy that stays running in the tray up to date: every few hours it
// checks, and installs only when no window, phone or scheduled task is using J.AI.
func idleUpdate() {
	for range time.Tick(3 * time.Hour) {
		now := time.Now().Unix()
		if !canAutoUpdate() || now-lastPing.Load() < 600 || now-lastRemote.Load() < 600 || tasksRunning() {
			continue
		}
		applyUpdate(true)
	}
}
