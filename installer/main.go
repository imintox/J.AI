//go:build windows

// J.AI Setup: per-user installer and uninstaller for J.AI (no admin rights needed).
// Usage: J.AI-Setup.exe [/silent]   |   uninstall.exe /uninstall [/silent]
package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

//go:embed payload/J.AI.exe
var app []byte

const (
	appName   = "J.AI"
	version   = "1.10.2"
	publisher = "imintox"
	regKey    = `HKCU\Software\Microsoft\Windows\CurrentVersion\Uninstall\J.AI`

	mbYesNo   = 0x4 | 0x20 // Yes/No + question icon
	mbInfo    = 0x40
	mbWarn    = 0x30
	mbSecond  = 0x100 // default to the second button (No)
	mbTopmost = 0x40000
	idYes     = 6
)

var msgBox = syscall.NewLazyDLL("user32.dll").NewProc("MessageBoxW")

func box(text string, flags uintptr) int {
	t, _ := syscall.UTF16PtrFromString(text)
	c, _ := syscall.UTF16PtrFromString(appName + " Setup")
	r, _, _ := msgBox.Call(0, uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(c)), flags|mbTopmost)
	return int(r)
}

func hidden(c *exec.Cmd) *exec.Cmd {
	if c.SysProcAttr == nil {
		c.SysProcAttr = &syscall.SysProcAttr{}
	}
	c.SysProcAttr.HideWindow = true
	c.SysProcAttr.CreationFlags = 0x08000000 // CREATE_NO_WINDOW
	return c
}

func run(name string, args ...string) error { return hidden(exec.Command(name, args...)).Run() }

func powershell(script string) error {
	return run("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script)
}

// psq quotes a string as a PowerShell single-quoted literal.
func psq(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func installDir() string { return filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", appName) }

func main() {
	args := strings.ToLower(strings.Join(os.Args[1:], " "))
	silent := strings.Contains(args, "/silent") || strings.Contains(args, "/s ") || strings.HasSuffix(args, "/s")
	if strings.Contains(args, "/uninstall") {
		uninstall(silent)
		return
	}
	install(silent)
}

func closeApp() {
	run("taskkill.exe", "/IM", "J.AI.exe", "/F")
	run("taskkill.exe", "/IM", "Lantern.exe", "/F")
	time.Sleep(600 * time.Millisecond)
}

func writeRetry(path string, data []byte) error {
	var err error
	for i := 0; i < 15; i++ {
		tmp := path + ".new"
		if err = os.WriteFile(tmp, data, 0o755); err == nil {
			os.Remove(path)
			if err = os.Rename(tmp, path); err == nil {
				return nil
			}
		}
		time.Sleep(400 * time.Millisecond)
	}
	return err
}

func copySelf(dst string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if strings.EqualFold(filepath.Clean(self), filepath.Clean(dst)) {
		return nil
	}
	b, err := os.ReadFile(self)
	if err != nil {
		return err
	}
	return writeRetry(dst, b)
}

func ollamaInstalled() bool {
	if _, err := exec.LookPath("ollama"); err == nil {
		return true
	}
	for _, p := range []string{
		filepath.Join(os.Getenv("LOCALAPPDATA"), `Programs\Ollama\ollama.exe`),
		filepath.Join(os.Getenv("ProgramFiles"), `Ollama\ollama.exe`),
	} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

func openURL(u string) {
	hidden(exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", u)).Start()
}

func install(silent bool) {
	dir := installDir()
	exe := filepath.Join(dir, "J.AI.exe")
	if !silent {
		_, err := os.Stat(exe)
		verb := "Install"
		if err == nil {
			verb = "Update"
		}
		if box(verb+" J.AI on this PC?\n\nLocation: "+dir+"\n\nShortcuts will be added to the Start menu and desktop. Any older copy is closed and replaced. Your chats are kept.", mbYesNo) != idYes {
			return
		}
	}
	closeApp()
	// Remove older copies: the previous install's files and the retired Lantern build's leftovers.
	os.Remove(exe)
	os.Remove(filepath.Join(dir, "uninstall.exe"))
	os.RemoveAll(filepath.Join(os.Getenv("LOCALAPPDATA"), "Lantern"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fail(silent, err)
	}
	if err := writeRetry(exe, app); err != nil {
		fail(silent, errors.New("couldn't write J.AI.exe ("+err.Error()+"). Close J.AI and try again."))
	}
	un := filepath.Join(dir, "uninstall.exe")
	if err := copySelf(un); err != nil {
		fail(silent, err)
	}

	script := `$ErrorActionPreference='Stop';$w=New-Object -ComObject WScript.Shell;` +
		`foreach($d in @([Environment]::GetFolderPath('Programs'),[Environment]::GetFolderPath('Desktop'))){` +
		`if(-not $d){continue};$s=$w.CreateShortcut((Join-Path $d 'J.AI.lnk'));` +
		`$s.TargetPath=` + psq(exe) + `;$s.WorkingDirectory=` + psq(dir) + `;$s.IconLocation=` + psq(exe+",0") + `;` +
		`$s.Description='Private AI chat for models on your PC';$s.Save()};` +
		`$u=$w.CreateShortcut((Join-Path ([Environment]::GetFolderPath('Programs')) 'Uninstall J.AI.lnk'));$u.TargetPath=` + psq(un) + `;$u.Arguments='/uninstall';$u.IconLocation=` + psq(exe+",0") + `;$u.Description='Remove J.AI from this PC';$u.Save()`
	scErr := powershell(script)

	vals := [][3]string{
		{"DisplayName", "REG_SZ", appName},
		{"DisplayVersion", "REG_SZ", version},
		{"Publisher", "REG_SZ", publisher},
		{"DisplayIcon", "REG_SZ", exe},
		{"InstallLocation", "REG_SZ", dir},
		{"UninstallString", "REG_SZ", `"` + un + `" /uninstall`},
		{"QuietUninstallString", "REG_SZ", `"` + un + `" /uninstall /silent`},
		{"NoModify", "REG_DWORD", "1"},
		{"NoRepair", "REG_DWORD", "1"},
		{"EstimatedSize", "REG_DWORD", strconv.Itoa((len(app) * 2) / 1024)},
	}
	for _, v := range vals {
		run("reg.exe", "add", regKey, "/v", v[0], "/t", v[1], "/d", v[2], "/f")
	}

	if silent {
		if !ollamaInstalled() {
			installOllama()
		}
		ensureOllamaRunning()
		launch(exe)
		return
	}
	msg := "J.AI is installed. You'll find it in the Start menu and on your desktop."
	if scErr != nil {
		msg = "J.AI is installed, but the shortcuts couldn't be created. You can run it from:\n" + exe
	}
	msg = checkRequirements(msg)
	if box(msg+"\n\nOpen J.AI now?", mbYesNo) == idYes {
		launch(exe)
	}
}

func hasCmd(name string) bool { _, err := exec.LookPath(name); return err == nil }

func hasPython() bool {
	if hasCmd("py") {
		return true
	}
	p, err := exec.LookPath("python")
	return err == nil && !strings.Contains(strings.ToLower(p), `\windowsapps\`)
}

func wingetCmd(id string) string {
	return "winget install -e --id " + id + " --accept-source-agreements --accept-package-agreements"
}

// console runs a command line in a visible console window (so downloads show progress) and waits.
func console(title, cmdline string) error {
	c := exec.Command(`C:\Windows\System32\cmd.exe`)
	// Go points the child's output at NUL, so send it back to the new console window (CON).
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x10, CmdLine: `cmd.exe /c title ` + title + ` & (` + cmdline + ` & echo. & echo Finished. This window closes in a few seconds. & timeout /t 4 /nobreak >NUL) >CON 2>&1 <CON`}
	return c.Run()
}

// installOllama uses winget when available, otherwise downloads the official installer.
func installOllama() {
	if hasCmd("winget") {
		console("J.AI Setup - installing Ollama", wingetCmd("Ollama.Ollama"))
		if ollamaInstalled() {
			return
		}
	}
	tmp := filepath.Join(os.TempDir(), "OllamaSetup.exe")
	console("J.AI Setup - downloading Ollama", `echo Downloading Ollama from ollama.com... & curl.exe -L --fail -o "`+tmp+`" https://ollama.com/download/OllamaSetup.exe`)
	if st, err := os.Stat(tmp); err == nil && st.Size() > 50<<20 {
		exec.Command(tmp, "/SILENT", "/NORESTART").Run()
		os.Remove(tmp)
	}
}

func uninstall(silent bool) {
	dir := installDir()
	if !silent && box("Uninstall J.AI?\n\nPlease close the J.AI window first.", mbYesNo) != idYes {
		return
	}
	closeApp()
	powershell(`foreach($d in @([Environment]::GetFolderPath('Programs'),[Environment]::GetFolderPath('Desktop'))){` +
		`if($d){Remove-Item -LiteralPath (Join-Path $d 'J.AI.lnk') -Force -ErrorAction SilentlyContinue;Remove-Item -LiteralPath (Join-Path $d 'Uninstall J.AI.lnk') -Force -ErrorAction SilentlyContinue}}`)
	run("reg.exe", "delete", regKey, "/f")
	run("reg.exe", "delete", `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`, "/v", "J.AI", "/f")
	os.Remove(filepath.Join(dir, "J.AI.exe"))

	if !silent && box("Also delete your J.AI chats, memory and settings?\n\nChoose No to keep them in case you reinstall later.", mbYesNo|mbSecond) == idYes {
		os.RemoveAll(filepath.Join(os.Getenv("LOCALAPPDATA"), appName))
		os.RemoveAll(filepath.Join(os.Getenv("APPDATA"), appName))
	}

	// Remove the install folder (including this uninstaller) after this process exits.
	c := exec.Command(`C:\Windows\System32\cmd.exe`)
	c.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /c ping 127.0.0.1 -n 3 >nul & rmdir /s /q "` + dir + `"`}
	hidden(c).Start()
	if !silent {
		box("J.AI was uninstalled.", mbInfo)
	}
}

func fail(silent bool, err error) {
	if !silent {
		box("Setup couldn't finish:\n\n"+err.Error(), mbWarn)
	}
	os.Exit(1)
}

// launch starts J.AI through Explorer so it sees a fresh PATH (tools installed a moment ago are found).
func launch(exe string) {
	if exec.Command("explorer.exe", exe).Start() != nil {
		exec.Command(exe).Start()
	}
}

type requirement struct {
	name, why, winget string
	have, required    bool
}

func ollamaExe() string {
	for _, p := range []string{
		filepath.Join(os.Getenv("LOCALAPPDATA"), `Programs\Ollama\ollama.exe`),
		filepath.Join(os.Getenv("ProgramFiles"), `Ollama\ollama.exe`),
	} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "ollama"
}

func ollamaGet(path string, v any) bool {
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Get("http://127.0.0.1:11434" + path)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if v != nil {
		json.NewDecoder(resp.Body).Decode(v)
	}
	return resp.StatusCode == 200
}

func ensureOllamaRunning() bool {
	if ollamaGet("/api/version", nil) {
		return true
	}
	app := filepath.Join(filepath.Dir(ollamaExe()), "ollama app.exe")
	if _, err := os.Stat(app); err == nil {
		exec.Command(app).Start()
	} else {
		hidden(exec.Command(ollamaExe(), "serve")).Start()
	}
	for i := 0; i < 20; i++ {
		time.Sleep(time.Second)
		if ollamaGet("/api/version", nil) {
			return true
		}
	}
	return false
}

func freeDiskGB(dir string) float64 {
	var free uint64
	p, _ := syscall.UTF16PtrFromString(dir)
	r, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW").Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&free)), 0, 0)
	if r == 0 {
		return -1
	}
	return float64(free) / (1 << 30)
}

func gpuLine() string {
	out, err := hidden(exec.Command("nvidia-smi", "--query-gpu=name,memory.total", "--format=csv,noheader")).Output()
	if err != nil || len(out) == 0 {
		return "not detected (models will run on the CPU, which is slow)"
	}
	return strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
}

func hasBrowser() bool {
	for _, p := range []string{
		filepath.Join(os.Getenv("ProgramFiles(x86)"), `Microsoft\Edge\Application\msedge.exe`),
		filepath.Join(os.Getenv("ProgramFiles"), `Microsoft\Edge\Application\msedge.exe`),
		filepath.Join(os.Getenv("ProgramFiles"), `Google\Chrome\Application\chrome.exe`),
		filepath.Join(os.Getenv("ProgramFiles(x86)"), `Google\Chrome\Application\chrome.exe`),
		filepath.Join(os.Getenv("LOCALAPPDATA"), `Google\Chrome\Application\chrome.exe`),
	} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

// checkRequirements shows what J.AI needs, installs what the user agrees to, makes sure
// Ollama is running, and offers a starter model. Returns the closing message.
func checkRequirements(done string) string {
	reqs := []requirement{
		{"Ollama", "runs the AI models (required)", "Ollama.Ollama", ollamaInstalled(), true},
		{"Node.js", "for most MCP connectors", "OpenJS.NodeJS.LTS", hasCmd("node"), false},
		{"uv", "for the Git and Time connectors", "astral-sh.uv", hasCmd("uv") || hasCmd("uvx"), false},
		{"Python", "for the Run Python tool", "Python.Python.3.12", hasPython(), false},
		{"Git", "for coding projects", "Git.Git", hasCmd("git"), false},
	}
	var sb strings.Builder
	sb.WriteString(done + "\n\nSystem check:\n")
	missing, needOllama := 0, false
	for _, r := range reqs {
		mark := "OK        "
		if !r.have {
			mark = "MISSING   "
			missing++
			if r.required {
				needOllama = true
			}
		}
		sb.WriteString("  " + mark + r.name + " - " + r.why + "\n")
	}
	if hasBrowser() {
		sb.WriteString("  OK        Edge or Chrome - shows the J.AI window\n")
	} else {
		sb.WriteString("  MISSING   Edge or Chrome - J.AI will open in your default browser instead\n")
	}
	sb.WriteString("\nGraphics card: " + gpuLine())
	if gb := freeDiskGB(installDir()); gb >= 0 {
		sb.WriteString(fmt.Sprintf("\nFree disk space: %.0f GB", gb))
		if gb < 25 {
			sb.WriteString(" (low: AI models need 5 to 20 GB each)")
		}
	}
	if missing == 0 {
		box(sb.String()+"\n\nEverything J.AI needs is installed.", mbInfo)
	} else {
		winget := hasCmd("winget")
		q := "\n\nInstall the missing items now?\n\nYes = install everything missing\nNo = install only what is required\nCancel = install nothing"
		if !winget {
			q += "\n\n(Windows' app installer, winget, wasn't found, so only Ollama can be installed automatically.)"
		}
		choice := box(sb.String()+q, 0x3|0x20)
		if choice == idYes || choice == 7 {
			if needOllama {
				installOllama()
				if !ollamaInstalled() {
					box("Ollama didn't finish installing. Get it from ollama.com/download, then open J.AI.", mbWarn)
					openURL("https://ollama.com/download/windows")
				}
			}
			if choice == idYes && winget {
				var cmds []string
				for _, r := range reqs[1:] {
					if !r.have {
						cmds = append(cmds, "echo. & echo Installing "+r.name+"... & "+wingetCmd(r.winget))
					}
				}
				if len(cmds) > 0 {
					console("J.AI Setup - installing tools", strings.Join(cmds, " & "))
				}
			}
		}
	}
	if !ollamaInstalled() {
		return "J.AI is installed, but it can't run models until Ollama is installed."
	}
	if !ensureOllamaRunning() {
		return "J.AI is installed. Ollama didn't start by itself, so open Ollama from the Start menu first."
	}
	var tags struct {
		Models []struct{ Name string } `json:"models"`
	}
	ollamaGet("/api/tags", &tags)
	if len(tags.Models) == 0 {
		if box("No AI model is installed yet.\n\nDownload a starter model now? (Gemma 4 12B, several GB. A window shows the progress.)\n\nYou can also choose models later in J.AI under Models.", mbYesNo) == idYes {
			console("J.AI Setup - downloading a starter model", `"`+ollamaExe()+`" pull gemma4:12b`)
		}
	}
	return "Setup is complete."
}
