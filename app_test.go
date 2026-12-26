package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestRate(t *testing.T) {
	var r rateControl
	r.reset(20000)
	n := time.Now()
	step := func(sec int, loss, rtt float64) {
		for i := 0; i < sec*2; i++ {
			n = n.Add(500 * time.Millisecond)
			r.update(n, loss, rtt)
		}
	}
	step(10, 0, 20)
	if r.cur != 20000 {
		t.Fatal("changed on a good network", r.cur)
	}
	step(10, 0.01, 40)
	if r.cur != 20000 {
		t.Fatal("too jumpy", r.cur)
	}
	step(8, 0, 400)
	if r.cur > 9000 {
		t.Fatal("did not back off", r.cur)
	}
	low := r.cur
	step(80, 0, 20)
	if r.cur != 20000 {
		t.Fatal("did not recover", low, r.cur)
	}
	step(60, 0.3, 20)
	if r.cur != 1500 {
		t.Fatal("floor", r.cur)
	}
}

func TestCommands(t *testing.T) {
	c := captureCandidates(VideoSettings{FPS: 30, Profile: "high", Height: 720}, Monitor{W: 1920, H: 1080}, 12000)[1]
	args := append([]string{"-loglevel", "error", "-nostats", "-stats_period", "0.02"}, c.args...)
	args = append(args, "-fps_mode", "passthrough", "-f", "flv", "-flush_packets", "1", "pipe:1")
	cmd := exec.Command(encoderPath(), args...)
	cmd.Stderr = os.Stderr
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	cmd.Start()
	defer cmd.Process.Kill()
	n, bytes := 0, 0
	var asked, got time.Time
	keys := []int{}
	readFLV(bufio.NewReader(out), func(au []byte, key bool, at time.Duration) {
		n++
		bytes += len(au)
		if key {
			keys = append(keys, n)
			if n > 1 && got.IsZero() {
				got = time.Now()
			}
		}
		switch n {
		case 60:
			fmt.Printf("12M target: %.1f Mbps\n", float64(bytes)*8/2/1e6)
			io.WriteString(in, "k")
			asked = time.Now()
		case 90:
			io.WriteString(in, "b3000\n")
		case 120:
			bytes = 0
		case 180:
			fmt.Printf("3M target: %.1f Mbps\n", float64(bytes)*8/2/1e6)
			cmd.Process.Kill()
		}
	})
	fmt.Println("key frames at", keys, "answered in", got.Sub(asked))
	if len(keys) < 2 {
		t.Fatal("no forced key frame")
	}
}
