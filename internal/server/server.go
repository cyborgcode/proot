// Package server exposes phoned's web UI and API: bearer-token auth, a REST
// API for apps, the store and settings, a live event stream, and terminals.
package server

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	qrcode "github.com/skip2/go-qrcode"

	"phoned/internal/config"
	"phoned/internal/gateway"
	"phoned/internal/notify"
	"phoned/internal/sched"
	"phoned/internal/supervisor"
)

// Options configure the server.
type Options struct {
	Listen   string // address of the home screen
	AppPorts [2]int // range for the pages of web apps
	Version  string
	Web      fs.FS
}

type Server struct {
	opt    Options
	sup    *supervisor.Supervisor
	gate   *gateway.Gateway
	hub    *hub
	assets *assets
	token  string
}

func New(opt Options) (*Server, error) {
	if err := config.EnsureDirs(); err != nil {
		return nil, err
	}
	sup, err := supervisor.New()
	if err != nil {
		return nil, err
	}
	token, err := loadOrCreateToken()
	if err != nil {
		return nil, err
	}
	host, _, err := net.SplitHostPort(opt.Listen)
	if err != nil {
		return nil, fmt.Errorf("bad listen address %q: %w", opt.Listen, err)
	}
	as, err := newAssets(opt.Web)
	if err != nil {
		return nil, err
	}
	s := &Server{opt: opt, sup: sup, token: token, assets: as,
		gate: gateway.New(host, opt.AppPorts[0], opt.AppPorts[1], token, sup.Store)}
	s.hub = newHub(s)
	return s, nil
}

func loadOrCreateToken() (string, error) {
	b, err := os.ReadFile(config.TokenFile())
	if err == nil && len(strings.TrimSpace(string(b))) >= 16 {
		return strings.TrimSpace(string(b)), nil
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw)
	if err := os.WriteFile(config.TokenFile(), []byte(token+"\n"), 0o600); err != nil {
		return "", err
	}
	return token, nil
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /", s.assets)
	for pattern, h := range map[string]http.HandlerFunc{
		"GET /api/status":              s.handleStatus,
		"POST /api/apps":               s.handleCreateApp,
		"GET /api/apps/{id}":           s.handleGetApp,
		"PATCH /api/apps/{id}":         s.handlePatchApp,
		"DELETE /api/apps/{id}":        s.handleDeleteApp,
		"POST /api/apps/{id}/action":   s.handleAction,
		"POST /api/apps/{id}/open":     s.handleOpen,
		"GET /api/apps/{id}/crash":     s.handleCrashLog,
		"POST /api/restart-killed":     s.handleRestartKilled,
		"GET /api/store":               s.handleStore,
		"POST /api/store/{id}/install": s.handleInstall,
		"POST /api/windows":            s.handleNewWindow,
		"DELETE /api/windows/{id}":     s.handleKillWindow,
		"POST /api/windows/{id}/adopt": s.handleAdopt,
		"GET /api/settings":            s.handleGetSettings,
		"PATCH /api/settings":          s.handlePatchSettings,
		"GET /api/events":              s.handleEvents,
		"GET /api/term":                s.handleTerm,
	} {
		mux.HandleFunc(pattern, s.auth(h))
	}
	return mux
}

// ListenAndServe starts the server and prints connect instructions + QR.
func (s *Server) ListenAndServe() error {
	ln, err := net.Listen("tcp", s.opt.Listen)
	if err != nil {
		return err
	}
	s.syncGateway()
	go s.hub.run()
	go notify.New(s.sup.Store).Run()
	go sched.New(s.sup.Store, s.sup).Run()

	s.printWelcome(ln.Addr().(*net.TCPAddr))
	srv := &http.Server{Handler: s.routes(), ReadHeaderTimeout: 20 * time.Second}
	return srv.Serve(ln)
}

// syncGateway brings the published web pages in line with apps.json.
func (s *Server) syncGateway() {
	apps, err := s.sup.Store.Load()
	if err != nil {
		log.Print(err)
		return
	}
	s.gate.Sync(apps)
}

func (s *Server) printWelcome(a *net.TCPAddr) {
	urls := []string{}
	if a.IP.IsUnspecified() {
		urls = append(urls, fmt.Sprintf("http://127.0.0.1:%d/#t=%s", a.Port, s.token))
		for _, ip := range lanIPs() {
			urls = append(urls, fmt.Sprintf("http://%s:%d/#t=%s", ip, a.Port, s.token))
		}
	} else {
		urls = append(urls, fmt.Sprintf("http://%s/#t=%s", a.String(), s.token))
	}
	last := urls[len(urls)-1]
	fmt.Println()
	fmt.Println("  phoned is up. Open on this machine:")
	fmt.Println("    " + urls[0])
	if !a.IP.IsLoopback() {
		fmt.Println("  Or scan from another device that can reach this one:")
		if last != urls[0] {
			fmt.Println("    " + last)
		}
		if qr, err := qrcode.New(last, qrcode.Low); err == nil {
			fmt.Println(qr.ToSmallString(false))
		}
	} else {
		fmt.Println("  (only this machine can connect — to use it from elsewhere, pass")
		fmt.Println("   --listen <tailscale-ip>:8689, or --listen 0.0.0.0:8689 for your network)")
	}
	fmt.Printf("  Web apps open on ports %d-%d of the same address.\n", s.opt.AppPorts[0], s.opt.AppPorts[1])
	fmt.Println("  Token file: " + config.TokenFile())
	fmt.Println()
}

func lanIPs() []string {
	var out []string
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok || ipn.IP.To4() == nil || ipn.IP.IsLoopback() {
			continue
		}
		out = append(out, ipn.IP.String())
	}
	return out
}

// --- plumbing ---

// upgrader accepts any origin: the token is the boundary, and host names
// vary between LAN and tunnel access.
var upgrader = websocket.Upgrader{
	ReadBufferSize:    4096,
	WriteBufferSize:   4096,
	CheckOrigin:       func(r *http.Request) bool { return true },
	EnableCompression: true,
}

func (s *Server) auth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token == "" && r.Header.Get("Upgrade") != "" {
			token = r.URL.Query().Get("token") // browsers can't set headers on websockets
		}
		if subtle.ConstantTimeCompare([]byte(token), []byte(s.token)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		h(w, r)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

// readJSON decodes a small request body, answering 400 itself on failure.
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return false
	}
	return true
}
