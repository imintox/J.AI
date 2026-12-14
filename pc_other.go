//go:build !windows

package main

// PC control is Windows-only. These stand-ins let the rest of the app build and be tested.

import (
	"errors"
	"image"
	"image/color"
	"os"
)

var errNoPC = errors.New("PC control works on Windows only")

var fakeClip string

func screenSize() (int, int) { return 1920, 1080 }

func captureScreen() (*image.RGBA, error) {
	if os.Getenv("JAI_FAKE_PC") == "" {
		return nil, errNoPC
	}
	img := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
	for y := 0; y < 1080; y++ {
		for x := 0; x < 1920; x++ {
			img.Set(x, y, color.RGBA{uint8(x / 8), uint8(y / 5), 90, 255})
		}
	}
	return img, nil
}

func openWindows() []string { return []string{"Test window (active)", "Another window"} }

func fake() error {
	if os.Getenv("JAI_FAKE_PC") == "" {
		return errNoPC
	}
	return nil
}

func pcClick(x, y int, button string, double bool) error { return fake() }
func pcScroll(amount int)                                {}
func pcType(text string) error                           { return fake() }
func pcKey(combo string) error                           { return fake() }
func pcNotify(title, text string) error                  { return fake() }
func clipRead() (string, error)                          { return fakeClip, fake() }
func clipWrite(text string) error                        { fakeClip = text; return fake() }

const pcSupported = false

// Stand-ins for reading and using app windows (see uia_windows.go).
var fakeAct int

func openApp(name string) (string, error) {
	if err := fake(); err != nil {
		return "", err
	}
	return "Opened " + name + ".\n\n" + fakeUI(), nil
}
func pcWindows(action, title string) (string, error) {
	if err := fake(); err != nil {
		return "", err
	}
	return "Open windows, front to back:\n- Untitled - Notepad\n- Downloads", nil
}
func pcRead(title string) (string, error) {
	if err := fake(); err != nil {
		return "", err
	}
	return fakeUI(), nil
}
func pcAct(n int, action, text string, submit bool) (string, error) {
	if err := fake(); err != nil {
		return "", err
	}
	fakeAct++
	return "Clicked item.\n\nNow:\n" + fakeUI(), nil
}
func fakeUI() string {
	return "Window: \"Untitled - Notepad\"\n[1] MenuItem \"File\"\n[2] MenuItem \"Edit\"\n[3] Document \"Text editor\" = \"\"\n[4] Button \"Close\"\nUse pc_act with an item number to click it or type into it."
}
