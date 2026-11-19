package main

// Studio: image, video and audio generation through a ComfyUI server running on this PC.
// J.AI only relays a few ComfyUI API calls; ComfyUI does the generating.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

var (
	comfyMu   sync.Mutex
	comfyURL  string
	comfyAt   time.Time
	comfyHTTP = &http.Client{Timeout: 60 * time.Second}
)

func findComfy() string {
	comfyMu.Lock()
	defer comfyMu.Unlock()
	if time.Since(comfyAt) < 15*time.Second {
		return comfyURL
	}
	comfyAt = time.Now()
	cands := []string{"http://127.0.0.1:8188", "http://127.0.0.1:8000"}
	if e := strings.TrimRight(os.Getenv("JAI_COMFY_URL"), "/"); e != "" {
		cands = []string{e}
	}
	probe := &http.Client{Timeout: 900 * time.Millisecond}
	comfyURL = ""
	for _, u := range cands {
		resp, err := probe.Get(u + "/system_stats")
		if err != nil {
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		resp.Body.Close()
		if resp.StatusCode == 200 && bytes.Contains(b, []byte(`"devices"`)) {
			comfyURL = u
			break
		}
	}
	return comfyURL
}

func comfyHandler(w http.ResponseWriter, r *http.Request) {
	base := findComfy()
	op := strings.TrimPrefix(r.URL.Path, "/jai/comfy/")
	if op == "status" {
		out := map[string]any{"ok": base != "", "url": base, "checkpoints": []string{}}
		if base != "" {
			if resp, err := comfyHTTP.Get(base + "/object_info/CheckpointLoaderSimple"); err == nil {
				var j map[string]struct {
					Input struct {
						Required map[string][]json.RawMessage `json:"required"`
					} `json:"input"`
				}
				json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&j)
				resp.Body.Close()
				if c := j["CheckpointLoaderSimple"].Input.Required["ckpt_name"]; len(c) > 0 {
					var names []string
					if json.Unmarshal(c[0], &names) == nil && names != nil {
						out["checkpoints"] = names
					}
				}
			}
		}
		writeJSON(w, out)
		return
	}
	if base == "" {
		writeJSON(w, map[string]any{"error": "ComfyUI isn't running on this PC."})
		return
	}
	var target, method string
	var body io.Reader
	switch op {
	case "prompt":
		target, method, body = "/prompt", "POST", io.LimitReader(r.Body, 8<<20)
	case "interrupt":
		target, method = "/interrupt", "POST"
	case "history":
		target, method = "/history/"+url.PathEscape(r.URL.Query().Get("id")), "GET"
	case "view":
		q := url.Values{}
		for _, k := range []string{"filename", "subfolder", "type"} {
			q.Set(k, r.URL.Query().Get(k))
		}
		target, method = "/view?"+q.Encode(), "GET"
	default:
		http.NotFound(w, r)
		return
	}
	req, _ := http.NewRequest(method, base+target, body)
	if method == "POST" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := comfyHTTP.Do(req)
	if err != nil {
		writeJSON(w, map[string]any{"error": "ComfyUI stopped responding."})
		return
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	if op == "view" {
		w.Header().Set("Cache-Control", "private, max-age=86400")
		w.Header().Set("Content-Security-Policy", "sandbox")
	}
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}
