//go:build !windows

package main

import (
	"errors"
	"os/exec"
	"syscall"
)

func hide(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

func killTree(c *exec.Cmd) {
	if c != nil && c.Process != nil {
		syscall.Kill(-c.Process.Pid, syscall.SIGKILL) // the whole process group
		c.Process.Kill()
	}
}

func setStartup(on bool) {}

func runVisible(title, cmdline string) error { return errors.New("only supported on Windows") }
