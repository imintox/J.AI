package main

// Code workspace tools: let a model explore and change files, and run commands,
// inside one folder the user chose. Paths can never leave that folder.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"
)

var wsSkip = map[string]bool{".git": true, "node_modules": true, "dist": true, "build": true, ".venv": true, "venv": true, "__pycache__": true, "target": true, ".next": true, "vendor": true}

func wsResolve(root, rel string) (string, string, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		return "", "", errors.New("no workspace folder is set")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return "", "", err
	}
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return "", "", errors.New("workspace folder not found: " + root)
	}
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	rel = strings.TrimSpace(rel)
	if rel == "" {
		rel = "."
	}
	p := rel
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	p = filepath.Clean(p)
	check := p
	for { // resolve symlinks of the deepest existing parent
		if r, err := filepath.EvalSymlinks(check); err == nil {
			p = filepath.Join(r, strings.TrimPrefix(p, check))
			break
		}
		parent := filepath.Dir(check)
		if parent == check {
			break
		}
		check = parent
	}
	if p != root && !strings.HasPrefix(p, root+string(filepath.Separator)) {
		return "", "", errors.New("that path is outside the workspace folder")
	}
	return root, p, nil
}

func isText(b []byte) bool {
	if len(b) > 4096 {
		b = b[:4096]
		// don't let a character cut in half at the 4 KB mark make the file look binary
		if n := len(b); n > 0 {
			for k := 1; k <= utf8.UTFMax && k <= n; k++ {
				if utf8.RuneStart(b[n-k]) {
					if !utf8.FullRune(b[n-k:]) {
						b = b[:n-k]
					}
					break
				}
			}
		}
	}
	return !strings.ContainsRune(string(b), 0) && utf8.Valid(b) || len(b) == 0
}

func wsTool(parent context.Context, name, root, path, content, oldText, newText, query, command string, startLine, endLine int) (string, error) {
	root, p, err := wsResolve(root, path)
	if err != nil {
		return "", err
	}
	rel := func(x string) string { r, _ := filepath.Rel(root, x); return filepath.ToSlash(r) }
	switch name {
	case "list_files":
		var sb strings.Builder
		n := 0
		base := strings.Count(p, string(filepath.Separator))
		filepath.WalkDir(p, func(x string, d fs.DirEntry, err error) error {
			if err != nil || x == p {
				return nil
			}
			depth := strings.Count(x, string(filepath.Separator)) - base
			if d.IsDir() && (wsSkip[d.Name()] || depth > 3) {
				return filepath.SkipDir
			}
			if n >= 400 {
				return filepath.SkipAll
			}
			n++
			if d.IsDir() {
				sb.WriteString(rel(x) + "/\n")
			} else {
				sb.WriteString(rel(x) + "\n")
			}
			return nil
		})
		if n == 0 {
			return "(empty folder)", nil
		}
		if n >= 400 {
			sb.WriteString("…[more files not shown; list a subfolder]\n")
		}
		return sb.String(), nil
	case "read_file":
		b, err := os.ReadFile(p)
		if err != nil {
			return "", errors.New("can't read " + rel(p))
		}
		if !isText(b) {
			return "", errors.New(rel(p) + " is not a text file")
		}
		if startLine > 0 || endLine > 0 || len(b) > 60000 {
			lines := strings.Split(string(b), "\n")
			if startLine < 1 {
				startLine = 1
			}
			if endLine < startLine || endLine > len(lines) {
				endLine = len(lines)
			}
			if startLine > len(lines) {
				return "", fmt.Errorf("%s has only %d lines", rel(p), len(lines))
			}
			var sb strings.Builder
			last := startLine - 1
			for i := startLine - 1; i < endLine && sb.Len() < 60000; i++ {
				sb.WriteString(lines[i] + "\n")
				last = i + 1
			}
			note := fmt.Sprintf("[%s: lines %d-%d of %d]\n", rel(p), startLine, last, len(lines))
			if last < endLine || (startLine == 1 && last < len(lines)) {
				note = fmt.Sprintf("[%s: lines %d-%d of %d. Read more with start_line=%d]\n", rel(p), startLine, last, len(lines), last+1)
			}
			return note + sb.String(), nil
		}
		if len(b) > 60000 {
			return string(b[:60000]) + "\n…[truncated, file is " + fmt.Sprint(len(b)) + " bytes]", nil
		}
		return string(b), nil
	case "write_file":
		if p == root {
			return "", errors.New("give a file path")
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return "", err
		}
		old, rerr := os.ReadFile(p)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			return "", err
		}
		return fmt.Sprintf("Wrote %s (%d bytes).", rel(p), len(content)) + recordEdit(root, p, rerr == nil, string(old), content), nil
	case "edit_file":
		b, err := os.ReadFile(p)
		if err != nil {
			return "", errors.New("can't read " + rel(p))
		}
		s := string(b)
		if oldText == "" {
			return "", errors.New("old_text is empty")
		}
		if c := strings.Count(s, oldText); c == 0 {
			// models write \n even for Windows files: match with \r\n and keep the file's line endings
			lf := func(x string) string { return strings.ReplaceAll(x, "\r\n", "\n") }
			oldText, newText = strings.ReplaceAll(lf(oldText), "\n", "\r\n"), strings.ReplaceAll(lf(newText), "\n", "\r\n")
			switch c := strings.Count(s, oldText); {
			case c == 0:
				return "", errors.New("old_text was not found in " + rel(p) + ". Read the file again and copy the exact text.")
			case c > 1:
				return "", fmt.Errorf("old_text appears %d times in %s. Include more surrounding lines so it is unique.", c, rel(p))
			}
		} else if c > 1 {
			return "", fmt.Errorf("old_text appears %d times in %s. Include more surrounding lines so it is unique.", c, rel(p))
		}
		after := strings.Replace(s, oldText, newText, 1)
		if err := os.WriteFile(p, []byte(after), 0o644); err != nil {
			return "", err
		}
		return "Edited " + rel(p) + "." + recordEdit(root, p, true, string(b), after), nil
	case "search_files":
		if strings.TrimSpace(query) == "" {
			return "", errors.New("empty query")
		}
		q := strings.ToLower(query)
		var sb strings.Builder
		hits := 0
		filepath.WalkDir(p, func(x string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if wsSkip[d.Name()] && x != p {
					return filepath.SkipDir
				}
				return nil
			}
			if hits >= 60 {
				return filepath.SkipAll
			}
			if info, err := d.Info(); err != nil || info.Size() > 1<<20 {
				return nil
			}
			b, err := os.ReadFile(x)
			if err != nil || !isText(b) {
				return nil
			}
			for i, line := range strings.Split(string(b), "\n") {
				if strings.Contains(strings.ToLower(line), q) {
					if len(line) > 200 {
						line = line[:200]
					}
					fmt.Fprintf(&sb, "%s:%d: %s\n", rel(x), i+1, strings.TrimSpace(line))
					if hits++; hits >= 60 {
						break
					}
				}
			}
			return nil
		})
		if hits == 0 {
			return "No matches.", nil
		}
		return sb.String(), nil
	case "run_command":
		if strings.TrimSpace(command) == "" {
			return "", errors.New("empty command")
		}
		ctx, cancel := context.WithTimeout(parent, 120*time.Second)
		defer cancel()
		var cmd *exec.Cmd
		if runtime.GOOS == "windows" {
			cmd = exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", command)
		} else {
			cmd = exec.CommandContext(ctx, "sh", "-c", command)
		}
		cmd.Dir = root
		hide(cmd)
		stopWith(cmd)
		var buf capBuf
		cmd.Stdout, cmd.Stderr = &buf, &buf
		err := cmd.Run()
		if errors.Is(err, exec.ErrWaitDelay) { // it finished; something it started is still open
			err = nil
		}
		out := string(buf.b)
		if buf.full {
			out += "\n…[output truncated]"
		}
		if ctx.Err() == context.DeadlineExceeded {
			out += "\n[stopped: took longer than 120s]"
		} else if err != nil {
			out += "\n[" + err.Error() + "]"
		}
		if strings.TrimSpace(out) == "" {
			out = "(no output, finished OK)"
		}
		return out, nil
	}
	return "", errors.New("unknown tool")
}
