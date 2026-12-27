<p align="center">
  <img src="docs/banner.png" alt="PhonePad: your Windows PC in your phone's browser" width="100%">
</p>

# PhonePad

**Control your Windows PC from your phone over [Tailscale](https://tailscale.com).** Start one small app on the PC, open its address in your phone's browser, done. There is nothing to install on the phone.

- **30 or 60 fps**, switched with one button
- **Works like a trackpad:** the pointer continues from where it is and never jumps to your finger
- **Low delay:** video is encoded on your graphics card (NVIDIA or AMD, with a CPU fallback) and sent over WebRTC with buffering turned down
- **Keyboard button** with Esc, Ctrl, Alt, Win, arrows, F keys and shortcuts
- **Private:** it only listens on your Tailscale address and asks for a PIN

<p align="center"><img src=".github/status.svg" alt="Status card: how finished PhonePad is, my own scores, what works well, what could be better and what is next" width="100%"></p>

## Set up in 4 steps

You need Tailscale turned on, with the same account, on both the PC and the phone.

### 1. Download and extract

Get **[PhonePad.zip](https://github.com/Daniil15DDD/PhonePad/raw/main/download/PhonePad.zip)** on the PC, right click it and choose **Extract All**. Keep `PhonePad.exe` and `encoder.exe` in the same folder.

### 2. Run PhonePad.exe

If Windows shows a blue SmartScreen box, click **More info**, then **Run anyway**. It appears because the app is not signed.

<p align="center"><img src="docs/app.png" alt="PhonePad window with an example address, PIN and QR code" width="300"></p>

The address, PIN and QR code in this picture are examples. Yours will be different.

### 3. Click "Allow through Windows Firewall"

You only do this once. Accept the admin prompt. The rule only lets Tailscale addresses in.

### 4. Connect your phone

Scan the QR code with the phone's camera, or type the address into the browser and enter the PIN. The phone is remembered after that.

<p align="center">
  <img src="docs/pin.png" alt="Entering the PIN" width="31%">
  <img src="docs/keys.png" alt="Zoomed in with the keyboard keys open" width="31%">
  <img src="docs/settings.png" alt="Settings" width="31%">
</p>

## Controls

<p align="center"><img src="docs/controls.png" alt="Touch controls" width="100%"></p>

| On the phone | On the PC |
|---|---|
| Slide one finger | Move the pointer |
| Tap / tap twice | Click / double click |
| Two-finger tap | Right click |
| Three-finger tap | Middle click |
| Tap, touch again and slide | Drag |
| Two fingers | Scroll |
| Pinch | Zoom the view |
| Hold **Left** or **Right** and slide another finger | Drag with that button |

Turn the phone sideways for a bigger picture. The arrow at the end of the bar hides the buttons.

<p align="center"><img src="docs/land.png" alt="Landscape view" width="80%"></p>

## If something is off

| Problem | Try this |
|---|---|
| "Tailscale is not connected" | Turn Tailscale on. The address appears by itself. |
| The phone cannot open the page | Check Tailscale on the phone, then click **Allow through Windows Firewall** again. |
| Choppy or slow | Lower the quality or resolution in settings. The top line shows fps, network delay and bitrate. |
| Clicks do nothing in one program | That program runs as administrator. Run PhonePad as administrator too. |
| Anything else | Open an issue and describe it. The log is `%APPDATA%\PhonePad\log.txt`. Remove anything private before you share it. |

**Not supported:** sound, the lock screen and Windows admin prompts.

This is the first release and it has not been tried on many PCs yet. The PhonePad window shows which encoder is in use while a phone is connected.

## Build from source

The app is written in Go:

```bash
GOOS=windows CGO_ENABLED=0 go build -trimpath -ldflags "-H windowsgui -s -w" -o PhonePad.exe .
```

`encoder.exe` is a small FFmpeg 8.1 build with a short patch. `encoder/build.sh` builds it on Linux with mingw-w64 and nasm.

| File | What it does |
|---|---|
| `main_windows.go` | The PC window |
| `server.go` | Web server, PIN, Tailscale address |
| `session.go` | Video connection and bitrate control |
| `encoder.go` | Runs the screen capture and encoder |
| `input.go`, `platform_windows.go` | Mouse, keyboard, monitors |
| `web/index.html` | Everything the phone shows |

## License

GPL-2.0-or-later, see [LICENSE](LICENSE). Uses [FFmpeg](https://ffmpeg.org), [x264](https://www.videolan.org/developers/x264.html), [Pion WebRTC](https://github.com/pion/webrtc), [Gorilla WebSocket](https://github.com/gorilla/websocket) and [go-qrcode](https://github.com/skip2/go-qrcode). Not affiliated with Tailscale.
