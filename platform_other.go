//go:build !windows

// Test build only: a moving test picture instead of the screen, and logged input.
package main

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
)

func encoderPath() string    { return os.Getenv("PHONEPAD_ENCODER") }
func prepareCmd(*exec.Cmd)   {}
func adoptProcess(*exec.Cmd) {}
func wakeScreen()            {}
func keepAwake()             {}
func tailscaleIP() string    { return "127.0.0.1" }
func listMonitors() []Monitor {
	return []Monitor{{Name: "1", W: 1920, H: 1080}, {Name: "2", X: 1920, W: 1280, H: 720}}
}

var tx, ty = 960, 540

func sysMove(dx, dy int)          { tx += dx; ty += dy; log.Printf("IN move %d %d", dx, dy) }
func sysMoveTo(x, y int)          { tx, ty = x, y; log.Printf("IN moveto %d %d", x, y) }
func sysButton(b int, d bool)     { log.Printf("IN button %d %v", b, d) }
func sysWheel(dx, dy int)         { log.Printf("IN wheel %d %d", dx, dy) }
func sysUnicode(u uint16)         { log.Printf("IN char %q", string(rune(u))) }
func sysKey(vk uint16, d bool)    { log.Printf("IN key %#x %v", vk, d) }
func sysCursor() (int, int, bool) { return tx, ty, true }

func captureCandidates(v VideoSettings, m Monitor, kbps int) []candidate {
	w, h, _ := outSize(m, v.Height)
	src := fmt.Sprintf("testsrc2=size=%dx%d:rate=%d,format=yuv420p", w, h, v.FPS)
	return []candidate{
		{"broken on purpose", []string{"-f", "lavfi", "-i", "nosuchfilter"}},
		{"test picture", append([]string{"-re", "-f", "lavfi", "-i", src}, x264Args(v, kbps)...)},
	}
}

func main() {
	s := NewServer(os.Getenv("PHONEPAD_DIR"))
	go s.Run()
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt)
	<-c
}
