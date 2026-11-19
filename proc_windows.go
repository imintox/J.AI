//go:build windows

package main

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// hide stops helper tools (nvidia-smi) from flashing a console window.
func hide(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}

// killTree ends a server and its children (npx starts node as a child).
func killTree(c *exec.Cmd) {
	if c == nil || c.Process == nil {
		return
	}
	k := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(c.Process.Pid))
	hide(k)
	if k.Run() != nil {
		c.Process.Kill()
	}
}

// setStartup adds or removes J.AI from "start when Windows starts" (runs in the background).
func setStartup(on bool) {
	key := `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
	if on {
		exe, err := os.Executable()
		if err != nil {
			return
		}
		hideRun(exec.Command("reg.exe", "add", key, "/v", "J.AI", "/t", "REG_SZ", "/d", `"`+exe+`" --background`, "/f"))
	} else {
		hideRun(exec.Command("reg.exe", "delete", key, "/v", "J.AI", "/f"))
	}
}

func hideRun(c *exec.Cmd) { hide(c); c.Run() }

// runVisible runs a command line in a new, visible console window (used for winget installs).
func runVisible(title, cmdline string) error {
	c := exec.Command(`C:\Windows\System32\cmd.exe`)
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000,
		CmdLine: `cmd.exe /c start "` + title + `" cmd.exe /c "` + cmdline + ` & echo. & pause"`}
	return c.Start()
}
