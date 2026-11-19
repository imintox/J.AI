package main

// Studio: image, video and audio generation through a ComfyUI server running on this PC.
// J.AI only relays a few ComfyUI API calls; ComfyUI does the generating.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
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
		files := map[string][]string{}
		if base != "" {
			for _, f := range []string{"diffusion_models", "text_encoders", "vae", "loras"} {
				var l []string
				if resp, err := comfyHTTP.Get(base + "/models/" + f); err == nil {
					json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&l)
					resp.Body.Close()
				}
				if l == nil {
					l = []string{}
				}
				files[f] = l
			}
		}
		out["files"] = files
		writeJSON(w, out)
		return
	}
	if op == "packs" {
		packsHandler(w, r, base)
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
	case "free": // release ComfyUI's GPU memory so the chat model can load
		target, method, body = "/free", "POST", strings.NewReader(`{"unload_models":true,"free_memory":true}`)
	case "upload":
		target, method, body = "/upload/image", "POST", io.LimitReader(r.Body, 64<<20)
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
		if op == "upload" {
			req.Header.Set("Content-Type", r.Header.Get("Content-Type"))
		}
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

/* ---------- model packs: download ComfyUI model files for the user ---------- */

type packFile struct{ Folder, Name, URL string }

const hfComfy = "https://huggingface.co/Comfy-Org/"

// Sources are fixed here: the official ComfyUI repackaged files and Stability AI's SDXL repo.
var modelPacks = map[string][]packFile{
	"zimage": {
		{"diffusion_models", "z_image_turbo_bf16.safetensors", hfComfy + "z_image_turbo/resolve/main/split_files/diffusion_models/z_image_turbo_bf16.safetensors"},
		{"text_encoders", "qwen_3_4b.safetensors", hfComfy + "z_image_turbo/resolve/main/split_files/text_encoders/qwen_3_4b.safetensors"},
		{"vae", "ae.safetensors", hfComfy + "z_image_turbo/resolve/main/split_files/vae/ae.safetensors"},
	},
	"wan": {
		{"diffusion_models", "wan2.2_i2v_high_noise_14B_fp8_scaled.safetensors", hfComfy + "Wan_2.2_ComfyUI_Repackaged/resolve/main/split_files/diffusion_models/wan2.2_i2v_high_noise_14B_fp8_scaled.safetensors"},
		{"diffusion_models", "wan2.2_i2v_low_noise_14B_fp8_scaled.safetensors", hfComfy + "Wan_2.2_ComfyUI_Repackaged/resolve/main/split_files/diffusion_models/wan2.2_i2v_low_noise_14B_fp8_scaled.safetensors"},
		{"text_encoders", "umt5_xxl_fp8_e4m3fn_scaled.safetensors", hfComfy + "Wan_2.1_ComfyUI_repackaged/resolve/main/split_files/text_encoders/umt5_xxl_fp8_e4m3fn_scaled.safetensors"},
		{"vae", "wan_2.1_vae.safetensors", hfComfy + "Wan_2.2_ComfyUI_Repackaged/resolve/main/split_files/vae/wan_2.1_vae.safetensors"},
		{"loras", "wan2.2_i2v_lightx2v_4steps_lora_v1_high_noise.safetensors", hfComfy + "Wan_2.2_ComfyUI_Repackaged/resolve/main/split_files/loras/wan2.2_i2v_lightx2v_4steps_lora_v1_high_noise.safetensors"},
		{"loras", "wan2.2_i2v_lightx2v_4steps_lora_v1_low_noise.safetensors", hfComfy + "Wan_2.2_ComfyUI_Repackaged/resolve/main/split_files/loras/wan2.2_i2v_lightx2v_4steps_lora_v1_low_noise.safetensors"},
	},
	"sdxl": {
		{"checkpoints", "sd_xl_base_1.0.safetensors", "https://huggingface.co/stabilityai/stable-diffusion-xl-base-1.0/resolve/main/sd_xl_base_1.0.safetensors"},
	},
}

type packState struct {
	Pack     string `json:"pack"`
	File     string `json:"file"`
	Index    int    `json:"index"`
	Count    int    `json:"count"`
	Done     int64  `json:"done"`
	Total    int64  `json:"total"`
	Running  bool   `json:"running"`
	Finished bool   `json:"finished"`
	Err      string `json:"error,omitempty"`
}

var (
	packMu     sync.Mutex
	packSt     packState
	packCancel context.CancelFunc
)

func comfyModelDir(base, folder string) (string, error) {
	resp, err := comfyHTTP.Get(base + "/internal/folder_paths")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var m map[string][]string
	if json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&m) != nil || len(m[folder]) == 0 {
		return "", errors.New("couldn't find ComfyUI's " + folder + " folder")
	}
	for _, p := range m[folder] { // prefer the folder with the matching name
		if strings.EqualFold(filepath.Base(p), folder) {
			return p, nil
		}
	}
	return m[folder][0], nil
}

func runPack(ctx context.Context, base, name string) {
	files := modelPacks[name]
	set := func(f func(*packState)) { packMu.Lock(); f(&packSt); packMu.Unlock() }
	fail := func(err error) {
		set(func(s *packState) {
			s.Running = false
			if ctx.Err() != nil {
				s.Err = "Cancelled."
			} else {
				s.Err = err.Error()
			}
		})
	}
	for i, f := range files {
		dir, err := comfyModelDir(base, f.Folder)
		if err != nil {
			fail(err)
			return
		}
		dst := filepath.Join(dir, f.Name)
		set(func(s *packState) { s.File, s.Index, s.Done, s.Total = f.Name, i+1, 0, 0 })
		if st, err := os.Stat(dst); err == nil && st.Size() > 1<<20 {
			continue // already there
		}
		os.MkdirAll(dir, 0o755)
		url := f.URL
		if t := os.Getenv("JAI_PACK_BASE"); t != "" { // test override
			url = strings.Replace(url, "https://huggingface.co", strings.TrimRight(t, "/"), 1)
		}
		req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
		req.Header.Set("User-Agent", "J.AI/"+appVersion)
		var have int64 // resume a download that was interrupted earlier
		if st, err := os.Stat(dst + ".part"); err == nil && st.Size() > 0 {
			have = st.Size()
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
		}
		resp, err := (&http.Client{}).Do(req)
		if err != nil {
			if ctx.Err() == nil {
				err = errors.New("Could not reach Hugging Face. Check the internet connection, then press Install again; it resumes where it stopped.")
			}
			fail(err)
			return
		}
		if resp.StatusCode == 200 {
			have = 0
		}
		if resp.StatusCode != 200 && resp.StatusCode != 206 {
			resp.Body.Close()
			fail(fmt.Errorf("download of %s failed (HTTP %d)", f.Name, resp.StatusCode))
			return
		}
		want := resp.ContentLength
		if want > 0 {
			want += have
		}
		set(func(s *packState) { s.Done, s.Total = have, want })
		flag := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
		if have > 0 {
			flag = os.O_WRONLY | os.O_APPEND
		}
		out, err := os.OpenFile(dst+".part", flag, 0o644)
		if err != nil {
			resp.Body.Close()
			fail(err)
			return
		}
		buf := make([]byte, 1<<20)
		var werr error
		for {
			n, rerr := resp.Body.Read(buf)
			if n > 0 {
				if _, werr = out.Write(buf[:n]); werr != nil {
					break
				}
				set(func(s *packState) { s.Done += int64(n) })
			}
			if rerr != nil {
				if rerr != io.EOF {
					werr = rerr
				}
				break
			}
		}
		resp.Body.Close()
		out.Close()
		if werr != nil || (want > 0 && func() bool { st, _ := os.Stat(dst + ".part"); return st == nil || st.Size() != want }()) {
			if werr == nil { // size mismatch: start this file over next time
				os.Remove(dst + ".part")
			}
			fail(errors.New("The download of " + f.Name + " was interrupted. Press Install again to resume."))
			return
		}
		if err := os.Rename(dst+".part", dst); err != nil {
			fail(err)
			return
		}
	}
	set(func(s *packState) { s.Running, s.Finished = false, true })
}

func packsHandler(w http.ResponseWriter, r *http.Request, base string) {
	if r.Method == http.MethodPost {
		var req struct{ Pack, Action string }
		json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
		packMu.Lock()
		switch {
		case req.Action == "cancel":
			if packCancel != nil {
				packCancel()
			}
		case packSt.Running:
		case base == "":
			packSt = packState{Pack: req.Pack, Err: "ComfyUI isn't running on this PC."}
		case modelPacks[req.Pack] == nil:
			packSt = packState{Err: "unknown model pack"}
		default:
			ctx, cancel := context.WithCancel(context.Background())
			packCancel = cancel
			packSt = packState{Pack: req.Pack, Count: len(modelPacks[req.Pack]), Running: true}
			go runPack(ctx, base, req.Pack)
		}
		packMu.Unlock()
	}
	packMu.Lock()
	st := packSt
	packMu.Unlock()
	writeJSON(w, st)
}
