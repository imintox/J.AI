//go:build windows

package main

import (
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
