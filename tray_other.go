//go:build !windows

package main

func startTray(onOpen, onQuit func()) bool { return false }
func removeTray()                          {}
