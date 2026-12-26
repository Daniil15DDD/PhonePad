package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")

	pSendInput       = user32.NewProc("SendInput")
	pMapVirtualKey   = user32.NewProc("MapVirtualKeyW")
	pGetCursorPos    = user32.NewProc("GetCursorPos")
	pSetCursorPos    = user32.NewProc("SetCursorPos")
	pEnumDevices     = user32.NewProc("EnumDisplayDevicesW")
	pEnumSettings    = user32.NewProc("EnumDisplaySettingsW")
	pSetExecState    = kernel32.NewProc("SetThreadExecutionState")
	pSetDpiAwareness = user32.NewProc("SetProcessDpiAwarenessContext")
)

func encoderPath() string {
	exe, err := os.Executable()
	if err != nil {
		return "encoder.exe"
	}
	return filepath.Join(filepath.Dir(exe), "encoder.exe")
}

func prepareCmd(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true,
		CreationFlags: windows.CREATE_NO_WINDOW | windows.HIGH_PRIORITY_CLASS}
}

// The job closes with this app, so the encoder can never be left running.
var job = sync.OnceValue(func() windows.Handle {
	j, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	windows.SetInformationJobObject(j, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	return j
})

func adoptProcess(c *exec.Cmd) {
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(c.Process.Pid))
	if err != nil {
		return
	}
	defer windows.CloseHandle(h)
	windows.AssignProcessToJobObject(job(), h)
}

// tailscaleIP returns this PC's Tailscale IPv4 address (100.64.0.0/10), or "".
func tailscaleIP() string {
	if v := os.Getenv("PHONEPAD_IP"); v != "" {
		return v
	}
	_, ts, _ := net.ParseCIDR("100.64.0.0/10")
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && ts.Contains(n.IP) {
				return n.IP.String()
			}
		}
	}
	return ""
}

func captureCandidates(v VideoSettings, m Monitor, kbps int) []candidate {
	w, h, scaled := outSize(m, v.Height)
	grab := fmt.Sprintf("ddagrab=output_idx=%d:framerate=%d", v.Monitor, v.FPS)
	size := fmt.Sprintf("scale=%d:%d:flags=fast_bilinear", w, h)
	gpu := grab
	if scaled {
		gpu += fmt.Sprintf(",scale_d3d11=width=%d:height=%d:format=nv12", w, h)
	}
	cpu := grab + ",hwdownload,format=bgra," + size + ",format=nv12"

	nv := append([]string{"-c:v", "h264_nvenc", "-preset", "p4", "-tune", "ull", "-rc", "cbr", "-zerolatency", "1",
		"-delay", "0", "-bf", "0", "-g", "100000", "-forced-idr", "1", "-spatial-aq", "1", "-profile:v", v.Profile}, rateArgs(kbps, v.FPS)...)
	amdProfile := v.Profile
	if amdProfile == "baseline" {
		amdProfile = "constrained_baseline"
	}
	amd := append([]string{"-c:v", "h264_amf", "-usage", "ultralowlatency", "-quality", "balanced", "-rc", "cbr",
		"-g", "1000", "-bf", "0", "-forced_idr", "1", "-profile:v", amdProfile}, rateArgs(kbps, v.FPS)...)
	soft := x264Args(v, min(kbps, 20000))
	fc := func(chain string, enc []string) []string { return append([]string{"-filter_complex", chain}, enc...) }
	gdi := append([]string{"-f", "gdigrab", "-framerate", fmt.Sprint(v.FPS), "-offset_x", fmt.Sprint(m.X), "-offset_y", fmt.Sprint(m.Y),
		"-video_size", fmt.Sprintf("%dx%d", m.W, m.H), "-i", "desktop", "-vf", size + ",format=yuv420p"}, soft...)
	return []candidate{
		{"NVIDIA", fc(gpu, nv)},
		{"NVIDIA (compatible mode)", fc(cpu, nv)},
		{"AMD", fc(gpu, amd)},
		{"AMD (compatible mode)", fc(cpu, amd)},
		{"processor", fc(grab+",hwdownload,format=bgra,"+size+",format=yuv420p", soft)},
		{"processor (basic capture)", gdi},
	}
}

type displayDevice struct {
	cb      uint32
	name    [32]uint16
	str     [128]uint16
	flags   uint32
	id, key [128]uint16
}

type devMode struct {
	deviceName                              [32]uint16
	specVersion, driverVersion, size, extra uint16
	fields                                  uint32
	x, y                                    int32
	orientation, fixedOutput                uint32
	color, duplex, yres, ttOption, collate  int16
	formName                                [32]uint16
	logPixels                               uint16
	bits, width, height, flags, freq        uint32
	rest                                    [8]uint32
}

var (
	monMu   sync.Mutex
	monList []Monitor
	monAt   time.Time
)

func listMonitors() []Monitor {
	monMu.Lock()
	defer monMu.Unlock()
	if len(monList) > 0 && time.Since(monAt) < 2*time.Second {
		return monList
	}
	var out []Monitor
	for i := 0; i < 32; i++ {
		var d displayDevice
		d.cb = uint32(unsafe.Sizeof(d))
		if r, _, _ := pEnumDevices.Call(0, uintptr(i), uintptr(unsafe.Pointer(&d)), 0); r == 0 {
			break
		}
		if d.flags&1 == 0 { // not part of the desktop
			continue
		}
		var m devMode
		m.size = uint16(unsafe.Sizeof(m))
		if r, _, _ := pEnumSettings.Call(uintptr(unsafe.Pointer(&d.name[0])), 0xFFFFFFFF, uintptr(unsafe.Pointer(&m))); r == 0 {
			continue
		}
		out = append(out, Monitor{Name: fmt.Sprint(len(out) + 1), X: int(m.x), Y: int(m.y), W: int(m.width), H: int(m.height)})
	}
	monList, monAt = out, time.Now()
	return out
}

// On 64-bit Windows an INPUT record is 40 bytes with the event data starting at byte 8.
type mouseInput struct {
	kind, _           uint32
	dx, dy            int32
	data, flags, time uint32
	_                 uint32
	extra             uintptr
}

type keyInput struct {
	kind, _     uint32
	vk, scan    uint16
	flags, time uint32
	_           uint32
	extra       uintptr
	_           [8]byte
}

func sendMouse(dx, dy int, data int32, flags uint32) {
	in := mouseInput{kind: 0, dx: int32(dx), dy: int32(dy), data: uint32(data), flags: flags}
	pSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
}

func sendKey(vk, scan uint16, flags uint32) {
	in := keyInput{kind: 1, vk: vk, scan: scan, flags: flags}
	pSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
}

func sysMove(dx, dy int) { sendMouse(dx, dy, 0, 0x0001) }

func sysMoveTo(x, y int) { pSetCursorPos.Call(uintptr(x), uintptr(y)) }

func sysButton(b int, down bool) {
	f := [3]uint32{0x0002, 0x0008, 0x0020}[b]
	if !down {
		f <<= 1
	}
	sendMouse(0, 0, 0, f)
}

func sysWheel(dx, dy int) {
	if dy != 0 {
		sendMouse(0, 0, int32(dy), 0x0800)
	}
	if dx != 0 {
		sendMouse(0, 0, int32(dx), 0x1000)
	}
}

func sysUnicode(u uint16) {
	sendKey(0, u, 0x0004)
	sendKey(0, u, 0x0004|0x0002)
}

func sysKey(vk uint16, down bool) {
	scan, _, _ := pMapVirtualKey.Call(uintptr(vk), 0)
	var f uint32
	switch {
	case vk >= 0x21 && vk <= 0x28, vk == 0x2C, vk == 0x2D, vk == 0x2E, vk == 0x5B, vk >= 0xAD && vk <= 0xB3:
		f |= 0x0001 // extended key
	}
	if !down {
		f |= 0x0002
	}
	sendKey(vk, uint16(scan), f)
}

func sysCursor() (int, int, bool) {
	var p [2]int32
	r, _, _ := pGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
	return int(p[0]), int(p[1]), r != 0
}

// wakeScreen nudges the mouse so a sleeping display turns on before capture starts.
func wakeScreen() {
	keepAwake()
	sysMove(1, 0)
	sysMove(-1, 0)
}

func keepAwake() { pSetExecState.Call(0x1 | 0x2) }
