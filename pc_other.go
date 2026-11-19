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
