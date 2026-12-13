package main

// Shared app state (chats, memory, shared settings) kept on the PC so every
// device (the PC window and paired phones) sees the same chats.
// Clients push changed chats and pull changes since a revision number.

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

type convoRec struct {
	Rev  int64           `json:"rev"`
	Mod  int64           `json:"mod"`
	Data json.RawMessage `json:"data"`
}
type blobRec struct {
	Rev  int64           `json:"rev"`
	Ts   int64           `json:"ts"`
	Data json.RawMessage `json:"data"`
}
type appState struct {
	Rev      int64                `json:"rev"`
	Convos   map[string]*convoRec `json:"convos"`
	Deleted  map[string]int64     `json:"deleted"`
	Memory   *blobRec             `json:"memory"`
	Settings *blobRec             `json:"settings"`
}

var (
	stMu    sync.Mutex
	st      = &appState{Convos: map[string]*convoRec{}, Deleted: map[string]int64{}}
	stDirty bool
)

func dataDir() string {
	d, err := os.UserConfigDir()
	if err != nil {
		d = "."
	}
	return filepath.Join(d, "J.AI")
}

func statePath() string { return filepath.Join(dataDir(), "state.json") }

func backupPath() string { return statePath() + ".bak" }

func parseState(b []byte) *appState {
	var s appState
	if json.Unmarshal(b, &s) != nil {
		return nil
	}
	if s.Convos == nil {
		s.Convos = map[string]*convoRec{}
	}
	if s.Deleted == nil {
		s.Deleted = map[string]int64{}
	}
	return &s
}

// loadState reads the chats. A damaged state.json is kept aside (never overwritten)
// and the daily backup is used instead, so a bad write can't wipe every chat.
func loadState() {
	b, err := os.ReadFile(statePath())
	if err != nil && !os.IsNotExist(err) {
		return
	}
	if err == nil {
		if s := parseState(b); s != nil {
			st = s
			return
		}
		os.Rename(statePath(), statePath()+".damaged-"+time.Now().Format("20060102-150405"))
	}
	if b, err := os.ReadFile(backupPath()); err == nil {
		if s := parseState(b); s != nil {
			st = s
			stDirty = true
		}
	}
}

// saver writes the state file at most every 700 ms.
func stateSaver() {
	for range time.Tick(700 * time.Millisecond) {
		flushState()
	}
}

var writeMu sync.Mutex // one writer at a time (the saver and shutdown can overlap)

func flushState() {
	writeMu.Lock()
	defer writeMu.Unlock()
	stMu.Lock()
	if !stDirty {
		stMu.Unlock()
		return
	}
	b, err := json.Marshal(st)
	stDirty = false
	stMu.Unlock()
	if err != nil {
		return
	}
	os.MkdirAll(dataDir(), 0o700)
	// Once a day, keep the last good copy as state.json.bak before replacing it.
	if fi, err := os.Stat(backupPath()); err != nil || time.Since(fi.ModTime()) > 24*time.Hour {
		if cur, err := os.ReadFile(statePath()); err == nil && parseState(cur) != nil {
			if os.WriteFile(backupPath()+".tmp", cur, 0o600) == nil {
				os.Rename(backupPath()+".tmp", backupPath())
			}
		}
	}
	tmp := statePath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err == nil {
		err = os.Rename(tmp, statePath())
		if err == nil {
			return
		}
	}
	stMu.Lock() // the write failed (disk full, file locked): try again next tick
	stDirty = true
	stMu.Unlock()
}

type statePush struct {
	Convos   []json.RawMessage `json:"convos"`
	Deleted  []string          `json:"deleted"`
	Memory   *blobRec          `json:"memory"`
	Settings *blobRec          `json:"settings"`
}

func stateHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var p statePush
		if err := json.NewDecoder(io.LimitReader(r.Body, 512<<20)).Decode(&p); err != nil {
			http.Error(w, `{"error":"bad state"}`, http.StatusBadRequest)
			return
		}
		stMu.Lock()
		for _, id := range p.Deleted {
			if id == "" {
				continue
			}
			st.Rev++
			st.Deleted[id] = st.Rev
			delete(st.Convos, id)
		}
		for _, raw := range p.Convos {
			var head struct {
				ID  string `json:"id"`
				Mod int64  `json:"mod"`
			}
			if json.Unmarshal(raw, &head) != nil || head.ID == "" {
				continue
			}
			if _, gone := st.Deleted[head.ID]; gone {
				continue
			}
			if cur, ok := st.Convos[head.ID]; ok && cur.Mod > head.Mod {
				continue // a newer copy is already stored
			}
			st.Rev++
			st.Convos[head.ID] = &convoRec{Rev: st.Rev, Mod: head.Mod, Data: raw}
		}
		if p.Memory != nil && (st.Memory == nil || p.Memory.Ts >= st.Memory.Ts) {
			st.Rev++
			st.Memory = &blobRec{Rev: st.Rev, Ts: p.Memory.Ts, Data: p.Memory.Data}
		}
		if p.Settings != nil && (st.Settings == nil || p.Settings.Ts >= st.Settings.Ts) {
			st.Rev++
			st.Settings = &blobRec{Rev: st.Rev, Ts: p.Settings.Ts, Data: p.Settings.Data}
		}
		stDirty = true
		rev := st.Rev
		stMu.Unlock()
		writeJSON(w, map[string]any{"rev": rev})
		return
	}
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	stMu.Lock()
	defer stMu.Unlock()
	out := map[string]any{"rev": st.Rev}
	convos := []json.RawMessage{}
	for _, c := range st.Convos {
		if c.Rev > since {
			convos = append(convos, c.Data)
		}
	}
	out["convos"] = convos
	del := []string{}
	for id, rv := range st.Deleted {
		if rv > since {
			del = append(del, id)
		}
	}
	out["deleted"] = del
	if st.Memory != nil && st.Memory.Rev > since {
		out["memory"] = st.Memory
	}
	if st.Settings != nil && st.Settings.Rev > since {
		out["settings"] = st.Settings
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}
