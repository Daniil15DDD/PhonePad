package main

import (
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/webrtc/v4"
)

//go:embed web/index.html
var indexHTML []byte

const port = 8765

type Config struct {
	PIN   string `json:"pin"`
	Token string `json:"token"`
}

type Server struct {
	mu       sync.Mutex
	cfg      Config
	cfgPath  string
	addr     string // Tailscale IP being served, empty when offline
	fails    int
	lockedTo time.Time
	session  *Session
	status   string
	api      *webrtc.API

	onChange func()
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func newConfig() Config {
	n, _ := rand.Int(rand.Reader, big.NewInt(1000000))
	return Config{PIN: fmt.Sprintf("%06d", n.Int64()), Token: randHex(32)}
}

func NewServer(dir string) *Server {
	s := &Server{cfgPath: filepath.Join(dir, "config.json"), onChange: func() {}}
	if b, err := os.ReadFile(s.cfgPath); err == nil {
		json.Unmarshal(b, &s.cfg)
	}
	if len(s.cfg.PIN) != 6 || len(s.cfg.Token) != 64 {
		s.ResetPIN()
	}
	return s
}

// ResetPIN makes a new PIN, signs every phone out and disconnects the current one.
func (s *Server) ResetPIN() {
	s.mu.Lock()
	s.cfg = newConfig()
	b, _ := json.Marshal(s.cfg)
	os.WriteFile(s.cfgPath, b, 0o600)
	old := s.session
	s.mu.Unlock()
	if old != nil {
		old.Close("pin")
	}
}

func (s *Server) Info() (addr, pin, status string, connected bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addr, s.cfg.PIN, s.status, s.session != nil
}

func (s *Server) setStatus(t string) {
	s.mu.Lock()
	s.status = t
	s.mu.Unlock()
	s.onChange()
}

// Run serves on the Tailscale address only and follows it when it changes.
func (s *Server) Run() {
	for {
		ip := tailscaleIP()
		if ip == "" {
			time.Sleep(2 * time.Second)
			continue
		}
		if err := s.serve(ip); err != nil {
			log.Printf("serve %s: %v", ip, err)
			s.setStatus("Could not open port " + fmt.Sprint(port) + ": " + err.Error())
		}
		s.mu.Lock()
		s.addr = ""
		old := s.session
		s.mu.Unlock()
		if old != nil {
			old.Close("network")
		}
		s.onChange()
		time.Sleep(2 * time.Second)
	}
}

func (s *Server) serve(ip string) error {
	hostport := net.JoinHostPort(ip, fmt.Sprint(port))
	ln, err := net.Listen("tcp4", hostport)
	if err != nil {
		return err
	}
	defer ln.Close()
	pc, err := net.ListenPacket("udp4", hostport)
	if err != nil {
		return err
	}
	defer pc.Close()
	if u, ok := pc.(*net.UDPConn); ok {
		u.SetWriteBuffer(8 << 20)
		u.SetReadBuffer(1 << 20)
	}
	api, err := newAPI(pc)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.addr, s.api, s.status = ip, api, ""
	s.mu.Unlock()
	s.onChange()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Write(indexHTML)
	})
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("GET /ws", s.ws)
	srv := &http.Server{Handler: guard(mux), ReadHeaderTimeout: 10 * time.Second}
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(3 * time.Second):
				if tailscaleIP() != ip {
					srv.Close()
					return
				}
			}
		}
	}()
	err = srv.Serve(ln)
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

// guard blocks other websites open in a browser from talking to this server:
// the Host must be an address or a Tailscale name, and any Origin must match it.
func guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		host = strings.ToLower(strings.TrimSuffix(host, "."))
		okHost := net.ParseIP(host) != nil || strings.HasSuffix(host, ".ts.net") || !strings.Contains(host, ".")
		if o := r.Header.Get("Origin"); o != "" && o != "http://"+r.Host {
			okHost = false
		}
		if !okHost {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") == "" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	var in struct{ Pin string }
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 1000)).Decode(&in)
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Now().Before(s.lockedTo) {
		http.Error(w, "Too many wrong PINs. Wait a minute and try again.", http.StatusTooManyRequests)
		return
	}
	if subtle.ConstantTimeCompare([]byte(in.Pin), []byte(s.cfg.PIN)) != 1 {
		if s.fails++; s.fails >= 5 {
			s.fails, s.lockedTo = 0, time.Now().Add(time.Minute)
		}
		http.Error(w, "Wrong PIN.", http.StatusUnauthorized)
		return
	}
	s.fails = 0
	http.SetCookie(w, &http.Cookie{Name: "phonepad", Value: s.cfg.Token, Path: "/", MaxAge: 400 * 86400,
		HttpOnly: true, SameSite: http.SameSiteStrictMode})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) authed(r *http.Request) bool {
	c, err := r.Cookie("phonepad")
	if err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return subtle.ConstantTimeCompare([]byte(c.Value), []byte(s.cfg.Token)) == 1
}

var upgrader = websocket.Upgrader{CheckOrigin: func(r *http.Request) bool {
	return r.Header.Get("Origin") == "http://"+r.Host
}}

func (s *Server) ws(w http.ResponseWriter, r *http.Request) {
	ok := s.authed(r)
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetReadLimit(256 << 10)
	if !ok {
		conn.WriteJSON(map[string]any{"t": "auth"})
		return
	}
	s.mu.Lock()
	api := s.api
	s.mu.Unlock()
	sess := NewSession(s, conn, api)
	s.mu.Lock()
	old := s.session
	s.session = sess
	s.mu.Unlock()
	if old != nil {
		old.Close("replaced")
	}
	s.onChange()
	sess.Run()
	sess.Close("")
	s.mu.Lock()
	if s.session == sess {
		s.session, s.status = nil, ""
	}
	s.mu.Unlock()
	s.onChange()
}
