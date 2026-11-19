package main

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// GPU info from nvidia-smi (ships with the NVIDIA driver).
var gpuOnce sync.Once
var gpuInfo = map[string]any{}

func loadGPU() {
	{
		c := exec.Command("nvidia-smi", "--query-gpu=name,memory.total", "--format=csv,noheader,nounits")
		hide(c)
		out, err := c.Output()
		if err != nil {
			return
		}
		line := strings.SplitN(strings.TrimSpace(string(out)), "\n", 2)[0]
		parts := strings.Split(line, ",")
		if len(parts) == 2 {
			mb, _ := strconv.Atoi(strings.TrimSpace(parts[1]))
			gpuInfo = map[string]any{"name": strings.TrimSpace(parts[0]), "vramMB": mb}
		}
	}
}

// Download size of a model, read from the Ollama registry manifest.
var sizeMu sync.Mutex
var sizeCache = map[string]map[string]any{}
var regClient = &http.Client{Timeout: 12 * time.Second}

func sizeHandler(w http.ResponseWriter, r *http.Request) {
	name := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("name")))
	sizeMu.Lock()
	if v, ok := sizeCache[name]; ok {
		sizeMu.Unlock()
		writeJSON(w, v)
		return
	}
	sizeMu.Unlock()
	repo, tag := name, "latest"
	if i := strings.LastIndex(name, ":"); i > 0 {
		repo, tag = name[:i], name[i+1:]
	}
	if !strings.Contains(repo, "/") {
		repo = "library/" + repo
	}
	res := map[string]any{}
	req, _ := http.NewRequest("GET", "https://registry.ollama.ai/v2/"+repo+"/manifests/"+tag, nil)
	req.Header.Set("Accept", "application/vnd.docker.distribution.manifest.v2+json")
	resp, err := regClient.Do(req)
	if err != nil {
		writeJSON(w, map[string]any{"error": "offline"}) // not cached: retry later
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		res["error"] = "not found"
	} else {
		var m struct {
			Config struct{ Size int64 }   `json:"config"`
			Layers []struct{ Size int64 } `json:"layers"`
		}
		if json.NewDecoder(resp.Body).Decode(&m) == nil {
			total := m.Config.Size
			for _, l := range m.Layers {
				total += l.Size
			}
			res["size"] = total
		} else {
			res["error"] = "bad manifest"
		}
	}
	sizeMu.Lock()
	sizeCache[name] = res
	sizeMu.Unlock()
	writeJSON(w, res)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func ollamaAlive() bool {
	resp, err := (&http.Client{Timeout: 1500 * time.Millisecond}).Get(ollamaURL().String() + "/api/version")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == 200
}

// wakeHandler starts Ollama when it isn't running, then waits for it to answer.
func wakeHandler(w http.ResponseWriter, r *http.Request) {
	if !ollamaAlive() {
		started := false
		if runtime.GOOS == "windows" {
			for _, p := range []string{
				filepath.Join(os.Getenv("LOCALAPPDATA"), `Programs\Ollama\ollama app.exe`),
				filepath.Join(os.Getenv("ProgramFiles"), `Ollama\ollama app.exe`),
			} {
				if _, err := os.Stat(p); err == nil && exec.Command(p).Start() == nil {
					started = true
					break
				}
			}
		}
		if !started {
			c := exec.Command("ollama", "serve")
			hide(c)
			c.Start()
		}
		for i := 0; i < 20 && !ollamaAlive(); i++ {
			time.Sleep(time.Second)
		}
	}
	writeJSON(w, map[string]any{"ok": ollamaAlive()})
}
