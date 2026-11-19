package main

// Lists and removes the things J.AI installs besides itself: ComfyUI, its model packs, and the
// optional tools (Node.js, uv, Python, Git). Removal always runs in a visible window or after a
// confirmation in the app, and only from the PC itself.

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

var wingetIDs = map[string]string{"comfy": "Comfy.ComfyUI-Desktop", "git": "Git.Git", "node": "OpenJS.NodeJS.LTS", "python": "Python.Python.3.12", "uv": "astral-sh.uv", "ollama": "Ollama.Ollama"}

var instMu sync.Mutex

type instRecord struct {
	Items     []string `json:"items"`     // things J.AI (or its Setup) installed
	ModelRoot string   `json:"modelRoot"` // ComfyUI's models folder, remembered for when ComfyUI is closed
}

func instPath() string { return filepath.Join(dataDir(), "installed.json") }

func instLoad() instRecord {
	var r instRecord
	if b, err := os.ReadFile(instPath()); err == nil {
		json.Unmarshal(b, &r)
	}
	return r
}

func instUpdate(f func(*instRecord)) {
	instMu.Lock()
	defer instMu.Unlock()
	r := instLoad()
	f(&r)
	if b, err := json.Marshal(r); err == nil {
		os.MkdirAll(dataDir(), 0o755)
		os.WriteFile(instPath(), b, 0o644)
	}
}

func instMark(id string, on bool) {
	instUpdate(func(r *instRecord) {
		out := r.Items[:0]
		for _, x := range r.Items {
			if x != id {
				out = append(out, x)
			}
		}
		if on {
			out = append(out, id)
		}
		r.Items = out
	})
}

// comfyModelRoot finds ComfyUI's models folder: from the running ComfyUI, else the remembered one.
func comfyModelRoot() string {
	if base := findComfy(); base != "" {
		if dir, err := comfyModelDir(base, "checkpoints"); err == nil {
			root := filepath.Dir(dir)
			instUpdate(func(r *instRecord) { r.ModelRoot = root })
			return root
		}
	}
	if r := instLoad(); r.ModelRoot != "" {
		return r.ModelRoot
	}
	p := filepath.Join(os.Getenv("LOCALAPPDATA"), "Comfy-Desktop", "ComfyUI-Shared", "models")
	if st, err := os.Stat(p); err == nil && st.IsDir() {
		return p
	}
	return ""
}

func comfyDesktopInstalled() bool {
	for _, p := range []string{filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "ComfyUI"), filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "@comfyorgcomfyui-electron"), filepath.Join(os.Getenv("LOCALAPPDATA"), "Comfy-Desktop")} {
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			return true
		}
	}
	return findComfy() != ""
}

func dirSize(root string) (n int64) {
	filepath.Walk(root, func(_ string, st os.FileInfo, err error) error {
		if err == nil && !st.IsDir() {
			n += st.Size()
		}
		return nil
	})
	return
}

func installedHandler(w http.ResponseWriter, r *http.Request) {
	root := comfyModelRoot()
	if r.Method == http.MethodPost {
		var req struct{ Action, ID string }
		json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
		switch req.Action {
		case "uninstall":
			id := wingetIDs[req.ID]
			if id == "" {
				writeJSON(w, map[string]any{"error": "unknown item"})
				return
			}
			if err := runVisible("J.AI - removing "+id, "winget uninstall -e --id "+id); err != nil {
				writeJSON(w, map[string]any{"error": err.Error()})
				return
			}
			instMark(req.ID, false)
		case "removePack":
			files := modelPacks[req.ID]
			if files == nil || root == "" {
				writeJSON(w, map[string]any{"error": "Couldn't find that model pack."})
				return
			}
			packMu.Lock()
			busy := packSt.Running
			packMu.Unlock()
			if busy {
				writeJSON(w, map[string]any{"error": "A model pack is downloading. Cancel it first."})
				return
			}
			if base := findComfy(); base != "" { // let ComfyUI release the files first
				if resp, err := comfyHTTP.Post(base+"/free", "application/json", strings.NewReader(`{"unload_models":true,"free_memory":true}`)); err == nil {
					resp.Body.Close()
				}
			}
			var failed []string
			for _, f := range files { // only the exact file names of the pack, inside the models folder
				p := filepath.Join(root, f.Folder, f.Name)
				os.Remove(p + ".part")
				if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
					failed = append(failed, f.Name)
				}
			}
			if len(failed) > 0 {
				writeJSON(w, map[string]any{"error": "Couldn't delete " + strings.Join(failed, ", ") + ". Close ComfyUI and try again."})
				return
			}
		case "removeModels": // every ComfyUI model, for a full clean-up
			if root == "" || !strings.EqualFold(filepath.Base(root), "models") || !strings.Contains(strings.ToLower(root), "comfy") {
				writeJSON(w, map[string]any{"error": "Couldn't safely identify ComfyUI's models folder, so nothing was deleted."})
				return
			}
			entries, _ := os.ReadDir(root)
			for _, e := range entries {
				if e.IsDir() {
					sub, _ := os.ReadDir(filepath.Join(root, e.Name()))
					for _, f := range sub {
						os.RemoveAll(filepath.Join(root, e.Name(), f.Name()))
					}
				}
			}
		default:
			writeJSON(w, map[string]any{"error": "unknown action"})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
		return
	}
	rec := instLoad()
	by := map[string]bool{}
	for _, x := range rec.Items {
		by[x] = true
	}
	has := func(names ...string) bool {
		for _, n := range names {
			if _, err := exec.LookPath(n); err == nil {
				return true
			}
		}
		return false
	}
	type item struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Why   string `json:"why"`
		Have  bool   `json:"have"`
		ByJAI bool   `json:"byJai"`
	}
	items := []item{
		{"comfy", "ComfyUI", "Studio image and video generation", comfyDesktopInstalled(), by["comfy"]},
		{"node", "Node.js", "most MCP connectors", has("node"), by["node"]},
		{"uv", "uv", "the Git and Time connectors", has("uv", "uvx"), by["uv"]},
		{"python", "Python", "the Run Python tool", has("python", "py"), by["python"]},
		{"git", "Git", "coding projects", has("git"), by["git"]},
		{"ollama", "Ollama", "runs the AI models (J.AI needs it)", has("ollama") || ollamaAlive(), by["ollama"]},
	}
	type pack struct {
		ID    string `json:"id"`
		Bytes int64  `json:"bytes"`
		Files int    `json:"files"`
	}
	var packs []pack
	for id, files := range modelPacks {
		p := pack{ID: id}
		for _, f := range files {
			if root == "" {
				break
			}
			if st, err := os.Stat(filepath.Join(root, f.Folder, f.Name)); err == nil {
				p.Bytes += st.Size()
				p.Files++
			}
		}
		packs = append(packs, p)
	}
	var total int64
	if root != "" {
		total = dirSize(root)
	}
	writeJSON(w, map[string]any{"items": items, "packs": packs, "modelRoot": root, "modelBytes": total, "windows": uninstallerPath() != "" || os.PathSeparator == '\\'})
}
