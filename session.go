package main

import (
	"encoding/json"
	"log"
	"net"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/nack"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
)

const playoutDelayURI = "http://www.webrtc.org/experiments/rtp-hdrext/playout-delay"

// Tailscale's network carries packets of at most 1280 bytes. This leaves room for
// the IP, UDP, RTP and encryption headers so packets are never split.
const rtpPayload = 1160

func newAPI(pc net.PacketConn) (*webrtc.API, error) {
	m := &webrtc.MediaEngine{}
	fb := []webrtc.RTCPFeedback{{Type: "ccm", Parameter: "fir"}, {Type: "nack"}, {Type: "nack", Parameter: "pli"}}
	for i, p := range []string{"640c1f", "64001f", "4d001f", "42e01f", "42001f"} {
		if err := m.RegisterCodec(webrtc.RTPCodecParameters{
			RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
				SDPFmtpLine:  "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=" + p,
				RTCPFeedback: fb},
			PayloadType: webrtc.PayloadType(100 + i),
		}, webrtc.RTPCodecTypeVideo); err != nil {
			return nil, err
		}
	}
	if err := m.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: playoutDelayURI}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	reg := &interceptor.Registry{}
	resp, err := nack.NewResponderInterceptor(nack.ResponderSize(8192))
	if err != nil {
		return nil, err
	}
	reg.Add(resp)
	if err := webrtc.ConfigureRTCPReports(reg); err != nil {
		return nil, err
	}
	se := webrtc.SettingEngine{}
	se.SetLite(true)
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	se.SetICEUDPMux(webrtc.NewICEUDPMux(nil, pc))
	se.SetIncludeLoopbackCandidate(true)
	se.SetICETimeouts(5*time.Second, 12*time.Second, 2*time.Second)
	return webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(reg), webrtc.WithSettingEngine(se)), nil
}

type wsMsg struct {
	T   string        `json:"t"`
	SDP string        `json:"sdp"`
	Set VideoSettings `json:"set"`
}

// Session is one connected phone.
type Session struct {
	srv  *Server
	conn *websocket.Conn
	api  *webrtc.API
	wmu  sync.Mutex

	mu     sync.Mutex
	pc     *webrtc.PeerConnection
	track  *webrtc.TrackLocalStaticRTP
	dc     *webrtc.DataChannel
	enc    *Encoder
	set    VideoSettings
	live   bool
	closed bool
	stop   chan struct{}
	input  *Input
	rate   rateControl

	// Only touched by the encoder callback.
	seq     uint16
	delayID uint8
	began   time.Time
	pay     codecs.H264Payloader
	baseTS  uint32
	lastTS  uint32
	needKey bool
}

func NewSession(s *Server, c *websocket.Conn, api *webrtc.API) *Session {
	return &Session{srv: s, conn: c, api: api, stop: make(chan struct{}), input: NewInput(), began: time.Now()}
}

func (s *Session) send(v any) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	s.conn.WriteJSON(v)
}

func (s *Session) Run() {
	go s.pinger()
	s.conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	s.conn.SetPongHandler(func(string) error {
		return s.conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	})
	for {
		var m wsMsg
		if err := s.conn.ReadJSON(&m); err != nil {
			return
		}
		switch m.T {
		case "offer":
			if err := s.offer(m); err != nil {
				log.Printf("offer: %v", err)
				s.send(map[string]any{"t": "error", "text": err.Error()})
				return
			}
		case "set":
			s.apply(m.Set)
		}
	}
}

func (s *Session) pinger() {
	for {
		select {
		case <-s.stop:
			return
		case <-time.After(5 * time.Second):
			s.wmu.Lock()
			s.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(3*time.Second))
			s.wmu.Unlock()
		}
	}
}

var profileRE = regexp.MustCompile(`profile-level-id=([0-9a-fA-F]{6})`)

// pickProfile chooses the best H.264 profile the phone says it can decode.
func pickProfile(sdp string) (id, name string) {
	found := map[string]string{}
	for _, line := range strings.Split(sdp, "\n") {
		if !strings.Contains(line, "packetization-mode=1") {
			continue
		}
		if m := profileRE.FindStringSubmatch(line); m != nil {
			p := strings.ToLower(m[1])
			if _, ok := found[p[:2]]; !ok || strings.HasPrefix(p, "42e0") {
				found[p[:2]] = p
			}
		}
	}
	for _, c := range [][2]string{{"64", "high"}, {"4d", "main"}, {"42", "baseline"}} {
		if p := found[c[0]]; p != "" {
			return p, c[1]
		}
	}
	return "", ""
}

func (s *Session) offer(m wsMsg) error {
	id, profile := pickProfile(m.SDP)
	if id == "" {
		s.send(map[string]any{"t": "error", "text": "This phone browser has no H.264 video support. Try Chrome or Safari."})
		return nil
	}
	pc, err := s.api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.closed || s.pc != nil {
		s.mu.Unlock()
		pc.Close()
		return nil
	}
	s.pc = pc
	mons := listMonitors()
	m.Set.clamp(len(mons))
	m.Set.Profile = profile
	s.set = m.Set
	s.mu.Unlock()

	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
		SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=" + id}, "video", "screen")
	if err != nil {
		return err
	}
	pc.OnDataChannel(func(d *webrtc.DataChannel) {
		d.OnOpen(func() {
			s.mu.Lock()
			s.dc = d
			s.mu.Unlock()
			go s.cursorLoop(d)
		})
		d.OnMessage(func(msg webrtc.DataChannelMessage) { s.onInput(d, msg.Data) })
	})
	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		log.Printf("phone connection: %s", st)
		switch st {
		case webrtc.PeerConnectionStateConnected:
			s.mu.Lock()
			first := !s.live
			s.live = true
			s.mu.Unlock()
			if first {
				wakeScreen()
				s.startEncoder()
			}
		case webrtc.PeerConnectionStateFailed:
			go s.Close("lost")
		}
	})
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: m.SDP}); err != nil {
		return err
	}
	sender, err := pc.AddTrack(track)
	if err != nil {
		return err
	}
	ans, err := pc.CreateAnswer(nil)
	if err != nil {
		return err
	}
	done := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(ans); err != nil {
		return err
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
	s.mu.Lock()
	for _, h := range sender.GetParameters().HeaderExtensions {
		if h.URI == playoutDelayURI {
			s.delayID = uint8(h.ID)
		}
	}
	s.track = track
	s.mu.Unlock()
	go s.readRTCP(sender)
	s.send(map[string]any{"t": "answer", "sdp": pc.LocalDescription().SDP, "monitors": mons, "set": s.set})
	return nil
}

func (s *Session) startEncoder() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || !s.live {
		return
	}
	if s.enc != nil {
		s.enc.Stop()
	}
	s.rate.reset(s.set.Kbps)
	first := true
	s.enc = StartEncoder(s.set, s.set.Kbps, func(au []byte, key bool, at time.Duration) {
		s.writeFrame(au, key, at, &first)
	}, func(t string) {
		if name, ok := strings.CutPrefix(t, "ok:"); ok {
			first = true // timestamps start over whenever the capture restarts
			s.srv.setStatus("Encoder: " + name)
			go s.send(map[string]any{"t": "enc", "name": name})
			return
		}
		s.srv.setStatus(t)
		go s.send(map[string]any{"t": "note", "text": t})
	})
}

func (s *Session) apply(set VideoSettings) {
	set.clamp(len(listMonitors()))
	s.mu.Lock()
	set.Profile = s.set.Profile
	old := s.set
	s.set = set
	s.mu.Unlock()
	if old == set {
		return
	}
	if old.Monitor != set.Monitor {
		s.input.CenterOn(set.Monitor)
	}
	s.startEncoder()
}

func (s *Session) writeFrame(au []byte, key bool, at time.Duration, first *bool) {
	if *first {
		if !key {
			return
		}
		*first = false
		s.baseTS = uint32(time.Since(s.began).Milliseconds()*90) - uint32(at.Milliseconds()*90)
	}
	ts := s.baseTS + uint32(at.Milliseconds()*90)
	if int32(ts-s.lastTS) <= 0 {
		ts = s.lastTS + 90
	}
	s.lastTS = ts
	parts := s.pay.Payload(rtpPayload, au)
	for i, p := range parts {
		pkt := &rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: s.seq, Timestamp: ts, Marker: i == len(parts)-1}, Payload: p}
		s.seq++
		if s.delayID != 0 {
			// Ask the phone to show each picture at once instead of buffering.
			pkt.Header.SetExtension(s.delayID, []byte{0, 0, 0})
		}
		s.track.WriteRTP(pkt)
	}
}

func (s *Session) readRTCP(sender *webrtc.RTPSender) {
	for {
		pkts, _, err := sender.ReadRTCP()
		if err != nil {
			return
		}
		for _, p := range pkts {
			switch p := p.(type) {
			case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
				s.mu.Lock()
				e := s.enc
				s.mu.Unlock()
				if e != nil {
					e.ForceKey()
				}
			case *rtcp.ReceiverReport:
				for _, r := range p.Reports {
					s.adapt(float64(r.FractionLost)/256, 0)
				}
			}
		}
	}
}

func (s *Session) adapt(loss, rttMs float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if k, changed := s.rate.update(time.Now(), loss, rttMs); changed && s.enc != nil {
		log.Printf("bitrate now %d kbps", k)
		s.enc.SetBitrate(k)
	}
}

// rateControl lowers the bitrate when the network cannot keep up and raises it again later.
type rateControl struct {
	target, cur int
	base        float64 // lowest recent round trip
	badRTT      int
	lastCut     time.Time
	lastBad     time.Time
}

func (r *rateControl) reset(target int) {
	now := time.Now()
	*r = rateControl{target: target, cur: target, base: r.base, lastCut: now, lastBad: now}
}

func (r *rateControl) update(now time.Time, loss, rtt float64) (int, bool) {
	if r.target == 0 {
		return 0, false
	}
	bad := loss > 0.06
	if rtt > 0 {
		if r.base == 0 || rtt < r.base {
			r.base = rtt
		} else {
			r.base += (rtt - r.base) * 0.005
		}
		if rtt > r.base*2+80 {
			r.badRTT++
		} else {
			r.badRTT = 0
		}
		bad = bad || r.badRTT >= 3
	}
	if bad {
		r.lastBad = now
		floor := min(1500, r.target)
		if now.Sub(r.lastCut) > 1500*time.Millisecond && r.cur > floor {
			r.lastCut, r.badRTT = now, 0
			r.cur = max(r.cur*65/100, floor)
			return r.cur, true
		}
		return r.cur, false
	}
	if r.cur < r.target && now.Sub(r.lastBad) > 8*time.Second {
		r.lastBad = now // wait again before the next step up
		r.cur = min(r.cur*135/100, r.target)
		return r.cur, true
	}
	return r.cur, false
}

func (s *Session) cursorLoop(d *webrtc.DataChannel) {
	var lx, ly float64 = -9, -9
	t := time.NewTicker(25 * time.Millisecond)
	defer t.Stop()
	for n := 0; ; n++ {
		select {
		case <-s.stop:
			return
		case <-t.C:
		}
		if n%1200 == 0 {
			keepAwake()
		}
		s.mu.Lock()
		mon := s.set.Monitor
		s.mu.Unlock()
		x, y, ok := cursorPos(mon)
		if ok && (x != lx || y != ly) && d.BufferedAmount() < 4096 {
			lx, ly = x, y
			b, _ := json.Marshal([]any{"c", x, y})
			if d.SendText(string(b)) != nil {
				return
			}
		}
	}
}

func (s *Session) onInput(d *webrtc.DataChannel, data []byte) {
	var a []json.RawMessage
	if json.Unmarshal(data, &a) != nil || len(a) == 0 {
		return
	}
	str := func(i int) (v string) {
		if i < len(a) {
			json.Unmarshal(a[i], &v)
		}
		return
	}
	num := func(i int) (v float64) {
		if i < len(a) {
			json.Unmarshal(a[i], &v)
		}
		return max(min(v, 20000), -20000)
	}
	switch str(0) {
	case "m":
		s.input.Move(int(num(1)), int(num(2)))
	case "b":
		s.input.Button(int(num(1)), num(2) != 0)
	case "w":
		s.input.Wheel(int(num(1)), int(num(2)))
	case "t":
		s.input.Text(str(1))
	case "k": // key with modifiers, pressed and released
		var mods []string
		if len(a) > 2 {
			json.Unmarshal(a[2], &mods)
		}
		s.input.Combo(str(1), mods)
	case "p":
		// Echo right away; the phone measures the round trip.
		b, _ := json.Marshal([]any{"p", a[1:]})
		d.SendText(string(b))
	case "r":
		s.adapt(0, num(1))
	}
}

func (s *Session) Close(reason string) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	close(s.stop)
	pc, enc := s.pc, s.enc
	s.enc = nil
	s.mu.Unlock()
	if reason != "" {
		s.send(map[string]any{"t": "bye", "why": reason})
	}
	if enc != nil {
		enc.Stop()
	}
	s.input.ReleaseAll()
	if pc != nil {
		pc.Close()
	}
	s.conn.Close()
}
