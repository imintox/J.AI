package main

// Scheduled tasks: prompts that run on a schedule while J.AI is running (also in the
// background). Each run is saved as a new chat, which syncs to every device.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type task struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Prompt     string `json:"prompt"`
	Model      string `json:"model"`
	Kind       string `json:"kind"` // once, hourly, daily, weekdays, weekly
	Time       string `json:"time"` // HH:MM
	Weekday    int    `json:"weekday"`
	At         int64  `json:"at"`
	Web        bool   `json:"web"`
	Enabled    bool   `json:"enabled"`
	NextRun    int64  `json:"nextRun"`
	LastRun    int64  `json:"lastRun"`
	LastStatus string `json:"lastStatus"`
	Running    bool   `json:"running"`
}

var (
	tkMu  sync.Mutex
	tasks []*task
	runMu sync.Mutex // one task at a time (one GPU)
)

func tasksPath() string { return filepath.Join(dataDir(), "tasks.json") }

func loadTasks() {
	if b, err := os.ReadFile(tasksPath()); err == nil {
		json.Unmarshal(b, &tasks)
	}
	for _, t := range tasks {
		t.Running = false
	}
}

func saveTasksLocked() {
	b, _ := json.MarshalIndent(tasks, "", "  ")
	os.MkdirAll(dataDir(), 0o700)
	tmp := tasksPath() + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		os.Rename(tmp, tasksPath())
	}
}

func tasksActive() bool {
	tkMu.Lock()
	defer tkMu.Unlock()
	for _, t := range tasks {
		if t.Enabled || t.Running {
			return true
		}
	}
	return false
}

func tasksRunning() bool {
	tkMu.Lock()
	defer tkMu.Unlock()
	for _, t := range tasks {
		if t.Running {
			return true
		}
	}
	return false
}

func nextRun(t *task, from time.Time) int64 {
	h, m := 9, 0
	fmt.Sscanf(t.Time, "%d:%d", &h, &m)
	switch t.Kind {
	case "once":
		return t.At
	case "hourly":
		n := time.Date(from.Year(), from.Month(), from.Day(), from.Hour(), 0, 0, 0, from.Location())
		return n.Add(time.Hour).Unix()
	}
	n := time.Date(from.Year(), from.Month(), from.Day(), h, m, 0, 0, from.Location())
	for i := 0; i < 9; i++ {
		ok := n.After(from)
		if ok && t.Kind == "weekdays" && (n.Weekday() == time.Sunday || n.Weekday() == time.Saturday) {
			ok = false
		}
		if ok && t.Kind == "weekly" && int(n.Weekday()) != t.Weekday {
			ok = false
		}
		if ok {
			return n.Unix()
		}
		n = n.AddDate(0, 0, 1)
	}
	return 0
}

func taskLoop() {
	for range time.Tick(20 * time.Second) {
		now := time.Now().Unix()
		tkMu.Lock()
		var due []string
		for _, t := range tasks {
			if t.Enabled && !t.Running && t.NextRun > 0 && t.NextRun <= now {
				t.Running = true
				due = append(due, t.ID)
			}
		}
		tkMu.Unlock()
		for _, id := range due {
			go execTask(id)
		}
	}
}

func findTask(id string) *task {
	for _, t := range tasks {
		if t.ID == id {
			return t
		}
	}
	return nil
}

func execTask(id string) {
	runMu.Lock()
	defer runMu.Unlock()
	tkMu.Lock()
	t := findTask(id)
	if t == nil {
		tkMu.Unlock()
		return
	}
	cp := *t
	tkMu.Unlock()

	msgs, err := runTask(&cp)
	status := "Done"
	if err != nil {
		status = "Failed: " + err.Error()
		msgs = append(msgs, map[string]any{"id": randHex(6), "role": "assistant", "content": "", "model": cp.Model, "error": "Scheduled task failed: " + err.Error()})
	}
	addTaskConvo(&cp, msgs)

	tkMu.Lock()
	if t = findTask(id); t != nil {
		t.Running = false
		t.LastRun = time.Now().Unix()
		t.LastStatus = status
		if t.Kind == "once" {
			t.Enabled, t.NextRun = false, 0
		} else {
			t.NextRun = nextRun(t, time.Now())
		}
		saveTasksLocked()
	}
	tkMu.Unlock()
}

type chatResp struct {
	Message struct {
		Content   string `json:"content"`
		Thinking  string `json:"thinking"`
		ToolCalls []struct {
			Function struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls"`
	} `json:"message"`
	Error string `json:"error"`
}

var taskClient = &http.Client{Timeout: 20 * time.Minute}

func ollamaChat(body map[string]any) (*chatResp, error) {
	b, _ := json.Marshal(body)
	resp, err := taskClient.Post(ollamaURL().String()+"/api/chat", "application/json", bytes.NewReader(b))
	if err != nil {
		return nil, errors.New("couldn't reach Ollama")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	var r chatResp
	json.Unmarshal(raw, &r)
	if r.Error != "" {
		return nil, errors.New(r.Error)
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("Ollama returned HTTP %d", resp.StatusCode)
	}
	return &r, nil
}

func firstModel() string {
	resp, err := http.Get(ollamaURL().String() + "/api/tags")
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var r struct {
		Models []struct{ Name string } `json:"models"`
	}
	json.NewDecoder(resp.Body).Decode(&r)
	for _, m := range r.Models {
		if !strings.Contains(m.Name, "embed") {
			return m.Name
		}
	}
	return ""
}

func toolDef(name, desc, arg string) map[string]any {
	return map[string]any{"type": "function", "function": map[string]any{"name": name, "description": desc,
		"parameters": map[string]any{"type": "object", "properties": map[string]any{arg: map[string]any{"type": "string"}}, "required": []string{arg}}}}
}

// runTask runs the prompt, letting the model search and read the web when allowed.
func runTask(t *task) ([]map[string]any, error) {
	out := []map[string]any{{"id": randHex(6), "role": "user", "content": t.Prompt}}
	if t.Model == "" {
		t.Model = firstModel()
	}
	if t.Model == "" {
		return out, errors.New("no model installed")
	}
	now := time.Now()
	sys := "You are J.AI, running a scheduled task for the user on their own PC. Today is " + now.Format("Monday, January 2, 2006, 3:04 PM") +
		". Nobody is watching, so don't ask questions: complete the task and give the finished result in Markdown."
	var tools []map[string]any
	if t.Web {
		sys += " For anything current, use web_search, then fetch_url on the best results, and list the source links."
		tools = []map[string]any{
			toolDef("web_search", "Search the web. Returns titles, URLs and snippets.", "query"),
			toolDef("fetch_url", "Read the text of a web page.", "url"),
		}
	}
	msgs := []map[string]any{{"role": "system", "content": sys}, {"role": "user", "content": t.Prompt}}
	for i := 0; i < 7; i++ {
		body := map[string]any{"model": t.Model, "messages": msgs, "stream": false, "keep_alive": "10m", "options": map[string]any{"num_ctx": 16384}}
		if tools != nil && i < 6 {
			body["tools"] = tools
		}
		r, err := ollamaChat(body)
		if err != nil && tools != nil && strings.Contains(strings.ToLower(err.Error()), "tool") {
			tools = nil // model can't use tools: answer without them
			delete(body, "tools")
			r, err = ollamaChat(body)
		}
		if err != nil {
			return out, err
		}
		am := map[string]any{"id": randHex(6), "role": "assistant", "content": r.Message.Content, "thinking": r.Message.Thinking, "model": t.Model}
		if len(r.Message.ToolCalls) == 0 {
			if strings.TrimSpace(r.Message.Content) == "" {
				return out, errors.New("the model returned an empty reply")
			}
			out = append(out, am)
			return out, nil
		}
		msgs = append(msgs, map[string]any{"role": "assistant", "content": r.Message.Content, "tool_calls": r.Message.ToolCalls})
		var calls []map[string]any
		for _, tc := range r.Message.ToolCalls {
			name, args := tc.Function.Name, tc.Function.Arguments
			var res string
			var err error
			began := time.Now()
			switch name {
			case "web_search":
				q, _ := args["query"].(string)
				res, err = webSearch(q)
			case "fetch_url":
				u, _ := args["url"].(string)
				res, err = fetchURL(u)
			default:
				err = errors.New("unknown tool")
			}
			st := "done"
			if err != nil {
				res, st = "Error: "+err.Error(), "error"
			}
			msgs = append(msgs, map[string]any{"role": "tool", "tool_name": name, "content": res})
			calls = append(calls, map[string]any{"id": randHex(6), "fname": name, "tool": name, "args": args, "status": st, "result": res, "ms": time.Since(began).Milliseconds()})
		}
		am["calls"] = calls
		out = append(out, am)
	}
	return out, errors.New("the task took too many steps")
}

func addTaskConvo(t *task, msgs []map[string]any) {
	ms := time.Now().UnixMilli()
	id := "task" + randHex(6)
	conv := map[string]any{"id": id, "title": t.Name + " · " + time.Now().Format("Jan 2, 3:04 PM"), "messages": msgs, "updated": ms, "mod": ms, "task": t.ID}
	raw, _ := json.Marshal(conv)
	stMu.Lock()
	st.Rev++
	st.Convos[id] = &convoRec{Rev: st.Rev, Mod: ms, Data: raw}
	stDirty = true
	stMu.Unlock()
}

func tasksHandler(w http.ResponseWriter, r *http.Request) {
	var errMsg string
	if r.Method == http.MethodPost {
		var req struct {
			Action string `json:"action"`
			ID     string `json:"id"`
			Task   *task  `json:"task"`
		}
		json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
		tkMu.Lock()
		switch req.Action {
		case "save":
			n := req.Task
			if n == nil || strings.TrimSpace(n.Name) == "" || strings.TrimSpace(n.Prompt) == "" {
				errMsg = "A task needs a name and a prompt."
				break
			}
			if n.Kind == "once" && n.At == 0 {
				errMsg = "Pick a date and time."
				break
			}
			if n.Kind == "once" && n.At < time.Now().Add(-time.Minute).Unix() {
				errMsg = "That time has already passed. Pick a time in the future."
				break
			}
			if len(tasks) >= 50 {
				errMsg = "Too many tasks."
				break
			}
			n.ID, n.Enabled, n.Running, n.LastRun, n.LastStatus = randHex(6), true, false, 0, ""
			n.NextRun = nextRun(n, time.Now())
			tasks = append(tasks, n)
		case "toggle":
			if t := findTask(req.ID); t != nil {
				t.Enabled = !t.Enabled
				if t.Enabled && t.Kind == "once" && t.At <= time.Now().Unix() {
					t.Enabled = false // its time has passed: it would run right away
					errMsg = "That time has passed. Delete this task and make a new one."
				} else if t.Enabled {
					t.NextRun = nextRun(t, time.Now())
				}
			}
		case "delete":
			for i, t := range tasks {
				if t.ID == req.ID {
					tasks = append(tasks[:i], tasks[i+1:]...)
					break
				}
			}
		case "run":
			if t := findTask(req.ID); t != nil && !t.Running {
				t.Running = true
				go execTask(t.ID)
			}
		}
		saveTasksLocked()
		tkMu.Unlock()
	}
	tkMu.Lock()
	list := make([]task, 0, len(tasks))
	for _, t := range tasks {
		list = append(list, *t)
	}
	tkMu.Unlock()
	out := map[string]any{"tasks": list}
	if errMsg != "" {
		out["error"] = errMsg
	}
	writeJSON(w, out)
}
