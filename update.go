package main

// Updates: checks the project's GitHub Releases for a newer version. When the user
// agrees, downloads J.AI-Setup.exe, verifies it against the release's SHA256SUMS.txt,
// and runs it silently (it closes J.AI, replaces it and starts it again).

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
	"time"
)

const updateRepo = "imintox/J.AI"

type relInfo struct {
	Tag    string `json:"tag_name"`
	URL    string `json:"html_url"`
	Assets []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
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
	resp, err := (&http.Client{Timeout: 12 * time.Second}).Do(req)
	if err != nil {
		updErr = "Couldn't reach GitHub."
		return nil, updErr
	}
	defer resp.Body.Close()
	if resp.StatusCode == 404 {
		updErr = "No public release found yet."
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

func (r *relInfo) asset(name string) string {
	for _, a := range r.Assets {
		if a.Name == name {
			return a.URL
		}
	}
	return ""
}

func download(u, dst string, limit int64) error {
	if os.Getenv("JAI_UPDATE_API") == "" && !strings.HasPrefix(u, "https://github.com/"+updateRepo+"/releases/download/") {
		return errors.New("unexpected download address")
	}
	resp, err := (&http.Client{Timeout: 10 * time.Minute}).Get(u)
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
	_, err = io.Copy(f, io.LimitReader(resp.Body, limit))
	return err
}

func installUpdate(r *relInfo) error {
	setupURL, sumsURL := r.asset("J.AI-Setup.exe"), r.asset("SHA256SUMS.txt")
	if setupURL == "" || sumsURL == "" {
		return errors.New("this release has no installer attached")
	}
	dir, err := os.MkdirTemp("", "jai-update-")
	if err != nil {
		return err
	}
	setup, sums := filepath.Join(dir, "J.AI-Setup.exe"), filepath.Join(dir, "SHA256SUMS.txt")
	if err := download(sumsURL, sums, 1<<20); err != nil {
		os.RemoveAll(dir)
		return err
	}
	if err := download(setupURL, setup, 200<<20); err != nil {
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
	if err := exec.Command(setup, "/silent").Start(); err != nil {
		return errors.New("couldn't start the installer: " + err.Error())
	}
	return nil
}

func updateHandler(w http.ResponseWriter, r *http.Request, remote bool) {
	rel, msg := fetchRelease(r.URL.Query().Get("force") == "1")
	out := map[string]any{"current": appVersion, "canInstall": uninstallerPath() != "", "url": "https://github.com/" + updateRepo + "/releases/latest"}
	if rel != nil {
		out["latest"] = strings.TrimPrefix(rel.Tag, "v")
		out["available"] = newer(rel.Tag, appVersion)
		if rel.URL != "" {
			out["url"] = rel.URL
		}
	} else {
		out["note"] = msg
	}
	if r.Method == http.MethodPost {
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
				if err := installUpdate(rel); err != nil {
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
