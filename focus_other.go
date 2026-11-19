//go:build !windows

package main

import "fmt"

func focusWindow() bool { return false }
func allowFocus()       {}
func alert(text string) { fmt.Println(text) }
