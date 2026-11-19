package main

// Every file the coding agent writes or edits is backed up first, so the change can be shown as a
// diff and undone with one click.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type undoRec struct {
	Root    string `json:"root"`
	Path    string `json:"path"`
	Existed bool   `json:"existed"`
	Before  string `json:"before"`
	After   string `json:"after"` // hash of what was written, to notice later changes
	Kind    string `json:"kind"`  // "" for writes and edits, "delete" or "move"
	From    string `json:"from"`  // for moves: where the file was before
}

func undoDir() string { return filepath.Join(dataDir(), "undo") }

func hashOf(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:8]) }

// recordChange stores an undo record for a delete or move and returns the marker for the app.
func recordChange(rec undoRec) string {
	os.MkdirAll(undoDir(), 0o755)
	id := fmt.Sprintf("%d-%s", time.Now().UnixMilli(), hashOf(rec.Path + rec.Kind)[:6])
	b, _ := json.Marshal(rec)
	if os.WriteFile(filepath.Join(undoDir(), id+".json"), b, 0o600) != nil {
		return ""
	}
	return "\n[[undo:" + id + "]]\n"
}

// recordEdit saves the previous content and returns text to append to the tool result:
// an undo marker for the app plus a short diff the model can check its work against.
func recordEdit(root, p string, existed bool, before, after string) string {
	d := lineDiff(before, after, 70)
	if len(before) > 2<<20 {
		return "\n" + d
	}
	os.MkdirAll(undoDir(), 0o755)
	id := fmt.Sprintf("%d-%s", time.Now().UnixMilli(), hashOf(p + after)[:6])
	b, _ := json.Marshal(undoRec{Root: root, Path: p, Existed: existed, Before: before, After: hashOf(after)})
	if os.WriteFile(filepath.Join(undoDir(), id+".json"), b, 0o600) != nil {
		return "\n" + d
	}
	if l, _ := os.ReadDir(undoDir()); len(l) > 300 { // keep the newest 300
		names := make([]string, 0, len(l))
		for _, e := range l {
			names = append(names, e.Name())
		}
		sort.Strings(names)
		for _, n := range names[:len(names)-300] {
			os.Remove(filepath.Join(undoDir(), n))
		}
	}
	return "\n[[undo:" + id + "]]\n" + d
}

func undoEdit(root, id string, force bool) (string, error) {
	if id == "" || strings.ContainsAny(id, `/\.`) {
		return "", errors.New("unknown edit")
	}
	file := filepath.Join(undoDir(), id+".json")
	b, err := os.ReadFile(file)
	var rec undoRec
	if err != nil || json.Unmarshal(b, &rec) != nil {
		return "", errors.New("this edit can no longer be undone")
	}
	absRoot, _ := filepath.Abs(root)
	recRoot, _ := filepath.Abs(rec.Root)
	if !strings.EqualFold(absRoot, recRoot) && recRoot != filepath.VolumeName(recRoot)+string(filepath.Separator) {
		return "", errors.New("this edit belongs to a different workspace")
	}
	if r, err := filepath.Rel(recRoot, rec.Path); err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) || filepath.IsAbs(r) {
		return "", errors.New("this edit is outside the workspace")
	}
	switch rec.Kind {
	case "delete":
		if _, err := os.Stat(rec.Path); err == nil && !force {
			return "", errors.New("CHANGED: a new file with that name was created after the delete")
		}
		os.MkdirAll(filepath.Dir(rec.Path), 0o755)
		if err := os.WriteFile(rec.Path, []byte(rec.Before), 0o644); err != nil {
			return "", err
		}
		os.Remove(file)
		return "Restored " + filepath.Base(rec.Path) + ".", nil
	case "move":
		if r, err := filepath.Rel(recRoot, rec.From); err != nil || strings.HasPrefix(r, "..") {
			return "", errors.New("this move is outside the workspace")
		}
		if _, err := os.Stat(rec.From); err == nil {
			return "", errors.New("a file already exists where this one came from")
		}
		if err := os.Rename(rec.Path, rec.From); err != nil {
			return "", errors.New("couldn't move it back: the file is gone or in use")
		}
		os.Remove(file)
		return "Moved " + filepath.Base(rec.From) + " back.", nil
	}
	cur, cerr := os.ReadFile(rec.Path)
	if !force && (cerr != nil || hashOf(string(cur)) != rec.After) {
		return "", errors.New("CHANGED: the file was changed again after this edit")
	}
	if rec.Existed {
		err = os.WriteFile(rec.Path, []byte(rec.Before), 0o644)
	} else {
		err = os.Remove(rec.Path)
	}
	if err != nil {
		return "", err
	}
	os.Remove(file)
	return "Restored " + filepath.Base(rec.Path) + ".", nil
}

// lineDiff returns a compact +/- diff with two lines of context, at most max lines long.
func lineDiff(a, b string, max int) string {
	if a == b {
		return "(no change)"
	}
	x, y := strings.Split(strings.ReplaceAll(a, "\r\n", "\n"), "\n"), strings.Split(strings.ReplaceAll(b, "\r\n", "\n"), "\n")
	if a == "" {
		x = nil
	}
	if n := len(x); n > 0 && x[n-1] == "" { // a final newline is not an extra line
		x = x[:n-1]
	}
	if n := len(y); n > 0 && y[n-1] == "" {
		y = y[:n-1]
	}
	pre := 0
	for pre < len(x) && pre < len(y) && x[pre] == y[pre] {
		pre++
	}
	suf := 0
	for suf < len(x)-pre && suf < len(y)-pre && x[len(x)-1-suf] == y[len(y)-1-suf] {
		suf++
	}
	mx, my := x[pre:len(x)-suf], y[pre:len(y)-suf]
	type op struct {
		k byte
		s string
	}
	var ops []op
	if len(mx) <= 1500 && len(my) <= 1500 { // longest common subsequence on the changed middle
		n, m := len(mx), len(my)
		t := make([][]uint16, n+1)
		for i := range t {
			t[i] = make([]uint16, m+1)
		}
		for i := n - 1; i >= 0; i-- {
			for j := m - 1; j >= 0; j-- {
				if mx[i] == my[j] {
					t[i][j] = t[i+1][j+1] + 1
				} else if t[i+1][j] >= t[i][j+1] {
					t[i][j] = t[i+1][j]
				} else {
					t[i][j] = t[i][j+1]
				}
			}
		}
		i, j := 0, 0
		for i < n && j < m {
			switch {
			case mx[i] == my[j]:
				ops = append(ops, op{' ', mx[i]})
				i++
				j++
			case t[i+1][j] >= t[i][j+1]:
				ops = append(ops, op{'-', mx[i]})
				i++
			default:
				ops = append(ops, op{'+', my[j]})
				j++
			}
		}
		for ; i < n; i++ {
			ops = append(ops, op{'-', mx[i]})
		}
		for ; j < m; j++ {
			ops = append(ops, op{'+', my[j]})
		}
	} else {
		for _, l := range mx {
			ops = append(ops, op{'-', l})
		}
		for _, l := range my {
			ops = append(ops, op{'+', l})
		}
	}
	var all []op // add two lines of context on each side
	for i := pre - 2; i < pre; i++ {
		if i >= 0 {
			all = append(all, op{' ', x[i]})
		}
	}
	all = append(all, ops...)
	for i := 0; i < 2 && i < suf; i++ {
		all = append(all, op{' ', x[len(x)-suf+i]})
	}
	keep := make([]bool, len(all))
	for i, o := range all {
		if o.k != ' ' {
			for j := i - 2; j <= i+2; j++ {
				if j >= 0 && j < len(all) {
					keep[j] = true
				}
			}
		}
	}
	var sb strings.Builder
	add, del, shown, gap := 0, 0, 0, false
	for i, o := range all {
		if o.k == '+' {
			add++
		} else if o.k == '-' {
			del++
		}
		if !keep[i] {
			gap = true
			continue
		}
		if shown >= max {
			continue
		}
		if gap && shown > 0 {
			sb.WriteString("  ...\n")
		}
		gap = false
		s := o.s
		if len(s) > 240 {
			s = s[:240] + "…"
		}
		sb.WriteString(string(o.k) + " " + s + "\n")
		shown++
	}
	head := fmt.Sprintf("Diff (+%d -%d lines, starting near line %d):\n", add, del, pre+1)
	if shown >= max {
		sb.WriteString("  ... (diff shortened)\n")
	}
	return head + sb.String()
}
