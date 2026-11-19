//go:build !windows

package main

import "os/exec"

func hide(c *exec.Cmd) {}

func killTree(c *exec.Cmd) {
	if c != nil && c.Process != nil {
		c.Process.Kill()
	}
}

func setStartup(on bool) {}
