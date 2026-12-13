//go:build !windows

package main

// Other systems keep using a browser window.

var wvShow = make(chan struct{}, 1)

func runNativeWindow() bool     { return false }
func focusNative() bool         { return false }
func requestNativeWindow() bool { return false }
func openExternal(string)       {}
