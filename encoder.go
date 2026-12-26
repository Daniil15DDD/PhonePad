package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// VideoSettings is what the phone asks for.
type VideoSettings struct {
	FPS     int    `json:"fps"`
	Kbps    int    `json:"kbps"`
	Height  int    `json:"height"` // 0 = native
	Monitor int    `json:"monitor"`
	Profile string `json:"-"` // baseline, main or high, from the phone's decoder
}

func (v *VideoSettings) clamp(monitors int) {
	if v.FPS != 60 {
		v.FPS = 30
	}
	v.Kbps = min(max(v.Kbps, 1000), 80000)
	if v.Height != 0 {
		v.Height = min(max(v.Height, 480), 2160)
	}
	if v.Monitor < 0 || v.Monitor >= monitors {
		v.Monitor = 0
	}
}

// candidate is one way to capture and encode. The first that delivers frames wins.
type candidate struct {
	name string
	args []string
}

func outSize(m Monitor, height int) (w, h int, scaled bool) {
	w, h = m.W, m.H
	if height > 0 && h > height {
		w, h, scaled = w*height/h, height, true
	}
	if w > 4096 { // H.264 hardware limit
		w, h, scaled = 4096, h*4096/w, true
	}
	if w%2 != 0 || h%2 != 0 {
		scaled = true
	}
	return w &^ 1, h &^ 1, scaled
}

func rateArgs(kbps, fps int) []string {
	// A buffer of about four frames keeps every frame small enough to send right away.
	return []string{"-b:v", fmt.Sprintf("%dk", kbps), "-maxrate", fmt.Sprintf("%dk", kbps),
		"-bufsize", fmt.Sprintf("%dk", max(kbps*4/fps, 100))}
}

func x264Args(v VideoSettings, kbps int) []string {
	a := []string{"-c:v", "libx264", "-preset", "superfast", "-tune", "zerolatency", "-forced-idr", "1",
		"-profile:v", v.Profile, "-g", "100000", "-bf", "0"}
	return append(a, rateArgs(kbps, v.FPS)...)
}

// Encoder runs the capture process and restarts it when it dies
// (resolution change, UAC prompt, lock screen).
type Encoder struct {
	set      VideoSettings
	onFrame  func(annexB []byte, key bool, at time.Duration)
	onStatus func(string)

	mu      sync.Mutex
	stdin   io.Writer
	kbps    int
	lastKey time.Time
	cancel  context.CancelFunc
	done    chan struct{}
}

func StartEncoder(set VideoSettings, kbps int, onFrame func([]byte, bool, time.Duration), onStatus func(string)) *Encoder {
	ctx, cancel := context.WithCancel(context.Background())
	e := &Encoder{set: set, kbps: kbps, onFrame: onFrame, onStatus: onStatus, cancel: cancel, done: make(chan struct{})}
	go e.loop(ctx)
	return e
}

func (e *Encoder) Stop() {
	e.cancel()
	<-e.done
}

// ForceKey asks for a fresh full picture, for example after packet loss.
func (e *Encoder) ForceKey() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stdin != nil && time.Since(e.lastKey) > 250*time.Millisecond {
		e.lastKey = time.Now()
		io.WriteString(e.stdin, "k")
	}
}

func (e *Encoder) SetBitrate(kbps int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.kbps = kbps
	if e.stdin != nil {
		fmt.Fprintf(e.stdin, "b%d\n", kbps)
	}
}

func (e *Encoder) bitrate() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.kbps
}

func (e *Encoder) loop(ctx context.Context) {
	defer close(e.done)
	good, failures := -1, 0
	basicLimit := 20 * time.Second
	for ctx.Err() == nil {
		mons := listMonitors()
		if len(mons) == 0 {
			sleepCtx(ctx, time.Second)
			continue
		}
		set := e.set
		if set.Monitor >= len(mons) {
			set.Monitor = 0
		}
		cands := captureCandidates(set, mons[set.Monitor], e.bitrate())
		i := max(good, 0)
		if failures > 0 && good < 0 {
			i = (failures - 1) % len(cands)
		}
		start := time.Now()
		runCtx, stopRun := ctx, context.CancelFunc(func() {})
		if i == len(cands)-1 {
			// The basic capture can win just because the screen was locked for a moment.
			// Try the fast ones again after a while.
			runCtx, stopRun = context.WithTimeout(ctx, basicLimit)
		}
		frames, err := e.runOnce(runCtx, cands[i])
		retryFast := runCtx.Err() != nil && ctx.Err() == nil
		stopRun()
		if ctx.Err() != nil {
			return
		}
		log.Printf("capture %s ended after %d frames: %v", cands[i].name, frames, err)
		if retryFast {
			good, failures, basicLimit = -1, 0, 5*time.Minute
			continue
		}
		if frames > 0 {
			good, failures = i, 0
			if time.Since(start) < time.Second {
				sleepCtx(ctx, 300*time.Millisecond)
			}
			continue
		}
		// This one never produced a picture: move on to the next option.
		if good >= 0 {
			good, failures = -1, 0
		}
		if failures == 0 {
			failures = 1
		}
		failures++
		if (failures-1)%len(cands) == 0 {
			e.onStatus("Screen is not available right now (locked, or a Windows security prompt is open). Retrying.")
			sleepCtx(ctx, time.Second)
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (e *Encoder) runOnce(parent context.Context, c candidate) (frames int, err error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	args := append([]string{"-hide_banner", "-loglevel", "error", "-nostats", "-stats_period", "0.02"}, c.args...)
	args = append(args, "-fps_mode", "passthrough", "-an", "-f", "flv", "-flvflags", "no_duration_filesize", "-flush_packets", "1", "pipe:1")
	cmd := exec.CommandContext(ctx, encoderPath(), args...)
	prepareCmd(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return 0, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	var errOut tail
	cmd.Stderr = &errOut
	if err := cmd.Start(); err != nil {
		e.onStatus("Could not start encoder.exe. Extract the whole zip first and keep both files together.")
		sleepCtx(ctx, 2*time.Second)
		return 0, err
	}
	adoptProcess(cmd)
	e.mu.Lock()
	e.stdin = stdin
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.stdin = nil
		e.mu.Unlock()
		cancel()
		cmd.Wait()
	}()

	// Kill it if pictures stop coming.
	watchdog := time.AfterFunc(8*time.Second, cancel)
	defer watchdog.Stop()

	err = readFLV(bufio.NewReaderSize(stdout, 1<<20), func(au []byte, key bool, at time.Duration) {
		if frames == 0 {
			log.Printf("capture using %s", c.name)
			e.onStatus("ok:" + c.name)
		}
		frames++
		watchdog.Reset(5 * time.Second)
		e.onFrame(au, key, at)
	})
	time.Sleep(50 * time.Millisecond)
	if s := errOut.String(); s != "" {
		err = fmt.Errorf("%v: %s", err, s)
	}
	return frames, err
}

// tail keeps the last part of the encoder's error output.
type tail struct {
	mu sync.Mutex
	b  []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > 1500 {
		t.b = append([]byte(nil), t.b[len(t.b)-1500:]...)
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.b))
}

var startCode = []byte{0, 0, 0, 1}

// readFLV unpacks H.264 pictures from an FLV stream. FLV states each packet's size,
// so a picture is complete the moment it arrives; raw H.264 would cost one frame of delay.
func readFLV(r io.Reader, emit func(au []byte, key bool, at time.Duration)) error {
	var hdr [13]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}
	if string(hdr[:3]) != "FLV" {
		return errors.New("bad stream header")
	}
	var params []byte // SPS and PPS
	for {
		var t [11]byte
		if _, err := io.ReadFull(r, t[:]); err != nil {
			return err
		}
		size := int(t[1])<<16 | int(t[2])<<8 | int(t[3])
		ms := uint32(t[7])<<24 | uint32(t[4])<<16 | uint32(t[5])<<8 | uint32(t[6])
		body := make([]byte, size+4)
		if _, err := io.ReadFull(r, body); err != nil {
			return err
		}
		body = body[:size]
		if t[0] != 9 || size < 5 || body[0]&0x0f != 7 {
			continue
		}
		switch body[1] {
		case 0:
			p, err := parseAVCC(body[5:])
			if err != nil {
				return err
			}
			params = p
		case 1:
			key := body[0]>>4 == 1
			au := make([]byte, 0, size+len(params)+32)
			if key {
				au = append(au, params...)
			}
			for b := body[5:]; len(b) > 4; {
				n := int(binary.BigEndian.Uint32(b))
				b = b[4:]
				if n <= 0 || n > len(b) {
					break
				}
				switch b[0] & 0x1f {
				case 1, 5:
					au = append(append(au, startCode...), b[:n]...)
				}
				b = b[n:]
			}
			emit(au, key, time.Duration(ms)*time.Millisecond)
		}
	}
}

func parseAVCC(b []byte) ([]byte, error) {
	bad := errors.New("bad decoder config")
	if len(b) < 7 {
		return nil, bad
	}
	var out []byte
	pos := 5
	for pass := 0; pass < 2; pass++ {
		if pos >= len(b) {
			return nil, bad
		}
		n := int(b[pos])
		if pass == 0 {
			n &= 0x1f
		}
		pos++
		for ; n > 0; n-- {
			if pos+2 > len(b) {
				return nil, bad
			}
			l := int(binary.BigEndian.Uint16(b[pos:]))
			pos += 2
			if pos+l > len(b) {
				return nil, bad
			}
			out = append(append(out, startCode...), b[pos:pos+l]...)
			pos += l
		}
	}
	return out, nil
}
