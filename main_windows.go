package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"

	qrcode "github.com/skip2/go-qrcode"
	"golang.org/x/sys/windows"
)

var (
	pRegisterClass  = user32.NewProc("RegisterClassExW")
	pCreateWindow   = user32.NewProc("CreateWindowExW")
	pDefWindowProc  = user32.NewProc("DefWindowProcW")
	pGetMessage     = user32.NewProc("GetMessageW")
	pTranslate      = user32.NewProc("TranslateMessage")
	pDispatch       = user32.NewProc("DispatchMessageW")
	pIsDialogMsg    = user32.NewProc("IsDialogMessageW")
	pPostQuit       = user32.NewProc("PostQuitMessage")
	pPostMessage    = user32.NewProc("PostMessageW")
	pInvalidate     = user32.NewProc("InvalidateRect")
	pBeginPaint     = user32.NewProc("BeginPaint")
	pEndPaint       = user32.NewProc("EndPaint")
	pFillRect       = user32.NewProc("FillRect")
	pDrawText       = user32.NewProc("DrawTextW")
	pLoadCursor     = user32.NewProc("LoadCursorW")
	pLoadIcon       = user32.NewProc("LoadIconW")
	pSendMessage    = user32.NewProc("SendMessageW")
	pShowWindow     = user32.NewProc("ShowWindow")
	pMessageBox     = user32.NewProc("MessageBoxW")
	pFindWindow     = user32.NewProc("FindWindowW")
	pSetForeground  = user32.NewProc("SetForegroundWindow")
	pGetDpiSystem   = user32.NewProc("GetDpiForSystem")
	pAdjustRect     = user32.NewProc("AdjustWindowRectEx")
	pOpenClipboard  = user32.NewProc("OpenClipboard")
	pEmptyClipboard = user32.NewProc("EmptyClipboard")
	pSetClipboard   = user32.NewProc("SetClipboardData")
	pCloseClipboard = user32.NewProc("CloseClipboard")
	pGlobalAlloc    = kernel32.NewProc("GlobalAlloc")
	pGlobalLock     = kernel32.NewProc("GlobalLock")
	pGlobalUnlock   = kernel32.NewProc("GlobalUnlock")
	pMoveMemory     = kernel32.NewProc("RtlMoveMemory")
	pCreateFont     = gdi32.NewProc("CreateFontW")
	pCreateBrush    = gdi32.NewProc("CreateSolidBrush")
	pSelectObject   = gdi32.NewProc("SelectObject")
	pSetTextColor   = gdi32.NewProc("SetTextColor")
	pSetBkMode      = gdi32.NewProc("SetBkMode")
)

const (
	wmRefresh = 0x8001
	idCopy    = 101
	idFire    = 102
	idPIN     = 103
	winW      = 380
	winH      = 560
)

type wndClass struct {
	size, style                        uint32
	proc                               uintptr
	clsExtra, wndExtra                 int32
	inst, icon, cursor, bg, menu, name uintptr
	iconSm                             uintptr
}
type rect struct{ l, t, r, b int32 }
type winMsg struct {
	hwnd    uintptr
	msg     uint32
	wp, lp  uintptr
	time    uint32
	x, y    int32
	private uint32
}
type paintStruct struct {
	hdc   uintptr
	erase int32
	rc    rect
	rest  [2]int32
	rgb   [32]byte
}

var (
	server                       *Server
	hwnd                         uintptr
	scale                        = 1.0
	fontBig, fontText, fontTitle uintptr
	brushes                      = map[uint32]uintptr{}
)

func u16(s string) uintptr { p, _ := windows.UTF16PtrFromString(s); return uintptr(unsafe.Pointer(p)) }
func px(v int) int32       { return int32(float64(v)*scale + 0.5) }

func brush(rgb uint32) uintptr {
	if b, ok := brushes[rgb]; ok {
		return b
	}
	b, _, _ := pCreateBrush.Call(uintptr(rgb))
	brushes[rgb] = b
	return b
}

func fill(dc uintptr, l, t, r, b int32, rgb uint32) {
	rc := rect{l, t, r, b}
	pFillRect.Call(dc, uintptr(unsafe.Pointer(&rc)), brush(rgb))
}

func text(dc uintptr, s string, y, h int, font uintptr, rgb uint32) {
	pSelectObject.Call(dc, font)
	pSetTextColor.Call(dc, uintptr(rgb))
	rc := rect{px(20), px(y), px(winW - 20), px(y + h)}
	u, _ := windows.UTF16FromString(s)
	pDrawText.Call(dc, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)-1), uintptr(unsafe.Pointer(&rc)), 0x1|0x10|0x800) // centered, wrapped
}

func paint(h uintptr) {
	var ps paintStruct
	dc, _, _ := pBeginPaint.Call(h, uintptr(unsafe.Pointer(&ps)))
	defer pEndPaint.Call(h, uintptr(unsafe.Pointer(&ps)))
	fill(dc, 0, 0, px(winW), px(winH), 0xFFFFFF)
	pSetBkMode.Call(dc, 1)
	addr, pin, status, on := server.Info()
	const dark, grey, green, red = 0x2A1F1A, 0x7A6B62, 0x4E8A1E, 0x2B2BC4
	if addr == "" {
		if status != "" {
			text(dc, "Could not start", 60, 30, fontTitle, red)
			text(dc, status, 104, 120, fontText, grey)
			return
		}
		text(dc, "Tailscale is not connected", 60, 30, fontTitle, dark)
		text(dc, "Open Tailscale on this PC and turn it on. The address will show up here by itself.", 104, 60, fontText, grey)
		return
	}
	text(dc, "Open this on your phone", 16, 22, fontText, grey)
	text(dc, fmt.Sprintf("%s:%d", addr, port), 38, 34, fontBig, dark)
	text(dc, "PIN  "+pin[:3]+" "+pin[3:], 76, 26, fontTitle, dark)
	if q, err := qrcode.New(fmt.Sprintf("http://%s:%d/#%s", addr, port, pin), qrcode.Medium); err == nil {
		q.DisableBorder = true
		bm := q.Bitmap()
		cell := px(248) / int32(len(bm))
		left, top := (px(winW)-cell*int32(len(bm)))/2, px(114)
		for y, row := range bm {
			for x, v := range row {
				if v {
					fill(dc, left+int32(x)*cell, top+int32(y)*cell, left+int32(x+1)*cell, top+int32(y+1)*cell, dark)
				}
			}
		}
	}
	if on {
		text(dc, "Phone connected", 374, 22, fontTitle, green)
		text(dc, status, 400, 40, fontText, grey)
	} else {
		text(dc, "Ready. Scan the code or type the address.", 374, 22, fontText, grey)
		text(dc, "Keep this window open or minimized.", 396, 40, fontText, grey)
	}
}

func copyText(s string) {
	u, _ := windows.UTF16FromString(s)
	n := uintptr(len(u) * 2)
	if r, _, _ := pOpenClipboard.Call(hwnd); r == 0 {
		return
	}
	defer pCloseClipboard.Call()
	pEmptyClipboard.Call()
	h, _, _ := pGlobalAlloc.Call(2, n)
	p, _, _ := pGlobalLock.Call(h)
	if p == 0 {
		return
	}
	pMoveMemory.Call(p, uintptr(unsafe.Pointer(&u[0])), n)
	pGlobalUnlock.Call(h)
	pSetClipboard.Call(13, h)
}

// allowFirewall adds a rule for this app that only accepts Tailscale addresses.
// Windows shows its own admin prompt first.
func allowFirewall() {
	exe, _ := os.Executable()
	args := fmt.Sprintf(`/c netsh advfirewall firewall delete rule name=all program="%s" & netsh advfirewall firewall add rule name="PhonePad (Tailscale only)" dir=in action=allow program="%s" remoteip=100.64.0.0/10 profile=any enable=yes`, exe, exe)
	verb, _ := windows.UTF16PtrFromString("runas")
	file, _ := windows.UTF16PtrFromString("cmd.exe")
	a, _ := windows.UTF16PtrFromString(args)
	if err := windows.ShellExecute(windows.Handle(hwnd), verb, file, a, nil, 0); err != nil {
		log.Printf("firewall: %v", err)
	}
}

func wndProc(h uintptr, msg uint32, wp, lp uintptr) uintptr {
	switch msg {
	case 0x0002: // destroy
		pPostQuit.Call(0)
		return 0
	case 0x000F:
		paint(h)
		return 0
	case 0x0014: // background is painted in one go
		return 1
	case wmRefresh:
		pInvalidate.Call(h, 0, 0)
		return 0
	case 0x0111:
		switch wp & 0xffff {
		case idCopy:
			if addr, _, _, _ := server.Info(); addr != "" {
				copyText(fmt.Sprintf("http://%s:%d", addr, port))
			}
		case idFire:
			allowFirewall()
		case idPIN:
			r, _, _ := pMessageBox.Call(h, u16("Make a new PIN? Every phone will have to enter it again."), u16("PhonePad"), 0x4|0x20)
			if r == 6 {
				go func() { server.ResetPIN(); server.onChange() }()
			}
		}
		return 0
	}
	r, _, _ := pDefWindowProc.Call(h, uintptr(msg), wp, lp)
	return r
}

func font(size int, weight int) uintptr {
	f, _, _ := pCreateFont.Call(uintptr(-px(size)), 0, 0, 0, uintptr(weight), 0, 0, 0, 1, 0, 0, 5, 0, u16("Segoe UI"))
	return f
}

func main() {
	runtime.LockOSThread()
	if pSetDpiAwareness.Find() == nil {
		pSetDpiAwareness.Call(^uintptr(3)) // per monitor, so positions are real pixels
	}
	if _, err := windows.CreateMutex(nil, false, windows.StringToUTF16Ptr("Local\\PhonePadApp")); err == windows.ERROR_ALREADY_EXISTS {
		if w, _, _ := pFindWindow.Call(u16("PhonePadWindow"), 0); w != 0 {
			pShowWindow.Call(w, 9)
			pSetForeground.Call(w)
		}
		return
	}
	base, err := os.UserConfigDir()
	if err != nil {
		base = os.TempDir()
	}
	dir := filepath.Join(base, "PhonePad")
	os.MkdirAll(dir, 0o700)
	if f, err := os.Create(filepath.Join(dir, "log.txt")); err == nil {
		log.SetOutput(f)
	}
	if _, err := os.Stat(encoderPath()); err != nil {
		pMessageBox.Call(0, u16("encoder.exe is missing.\n\nExtract the whole zip to a folder first, then start PhonePad.exe from there."), u16("PhonePad"), 0x30)
		return
	}
	if pGetDpiSystem.Find() == nil {
		if d, _, _ := pGetDpiSystem.Call(); d > 0 {
			scale = float64(d) / 96
		}
	}
	server = NewServer(dir)

	var inst windows.Handle
	windows.GetModuleHandleEx(0, nil, &inst)
	cursor, _, _ := pLoadCursor.Call(0, 32512)
	icon, _, _ := pLoadIcon.Call(uintptr(inst), 1)
	wc := wndClass{proc: syscall.NewCallback(wndProc), inst: uintptr(inst), cursor: cursor, icon: icon, iconSm: icon, name: u16("PhonePadWindow")}
	wc.size = uint32(unsafe.Sizeof(wc))
	pRegisterClass.Call(uintptr(unsafe.Pointer(&wc)))
	fontBig, fontTitle, fontText = font(26, 600), font(18, 600), font(15, 400)

	const style = 0x00CA0000 // caption, close, minimize
	rc := rect{0, 0, px(winW), px(winH)}
	pAdjustRect.Call(uintptr(unsafe.Pointer(&rc)), style, 0, 0)
	hwnd, _, _ = pCreateWindow.Call(0, u16("PhonePadWindow"), u16("PhonePad"), style, 0x80000000, 0x80000000,
		uintptr(rc.r-rc.l), uintptr(rc.b-rc.t), 0, 0, uintptr(inst), 0)
	for i, b := range []struct {
		id   uintptr
		name string
	}{{idCopy, "Copy address"}, {idFire, "Allow through Windows Firewall"}, {idPIN, "New PIN"}} {
		x, y, w := 20, 512, 340
		if i != 1 {
			y, w = 474, 166
			if i == 2 {
				x = 194
			}
		}
		c, _, _ := pCreateWindow.Call(0, u16("BUTTON"), u16(b.name), 0x50010000, uintptr(px(x)), uintptr(px(y)),
			uintptr(px(w)), uintptr(px(32)), hwnd, b.id, uintptr(inst), 0)
		pSendMessage.Call(c, 0x0030, fontText, 1)
	}
	pShowWindow.Call(hwnd, 5)
	server.onChange = func() { pPostMessage.Call(hwnd, wmRefresh, 0, 0) }
	go server.Run()

	var m winMsg
	for {
		r, _, _ := pGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		if d, _, _ := pIsDialogMsg.Call(hwnd, uintptr(unsafe.Pointer(&m))); d != 0 {
			continue
		}
		pTranslate.Call(uintptr(unsafe.Pointer(&m)))
		pDispatch.Call(uintptr(unsafe.Pointer(&m)))
	}
	server.mu.Lock()
	s := server.session
	server.mu.Unlock()
	if s != nil {
		s.Close("exit")
	}
}
