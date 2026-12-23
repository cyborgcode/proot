// Package server exposes phoned's web UI and API: bearer-token auth, a REST
// API for apps, the store and settings, a live event stream, and terminals.
package server

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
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
	up     *updater
	onMain chan func() // to be called by ListenAndServe's caller
	terms  terms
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
	up, err := newUpdater()
	if err != nil {
		return nil, err
	}
	s := &Server{opt: opt, sup: sup, token: token, assets: as, up: up, onMain: make(chan func()),
		gate: gateway.New(host, opt.AppPorts[0], opt.AppPorts[1], token, sup.Store)}
	s.up.exec = s.execOnMain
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
		"GET /api/windows/{id}":        s.handleGetWindow,
		"DELETE /api/windows/{id}":     s.handleKillWindow,
		"POST /api/windows/{id}/adopt": s.handleAdopt,
		"GET /api/settings":            s.handleGetSettings,
		"PATCH /api/settings":          s.handlePatchSettings,
		"GET /api/update":              s.handleGetUpdate,
		"POST /api/update":             s.handleUpdate,
		"POST /api/update/check":       s.handleCheckUpdate,
		"POST /api/restart":            s.handleRestart,
		"GET /api/events":              s.handleEvents,
		"GET /api/term":                s.handleTerm,
	} {
		mux.HandleFunc(pattern, s.auth(h))
	}
	return mux
}

// ListenAndServe starts the server and prints how to reach it. It has to be
// called on the main thread, because that's where restarting takes place.
func (s *Server) ListenAndServe() error {
	before := os.Getenv(beforeEnv)
	os.Unsetenv(beforeEnv) // not for the programs it starts
	ln, err := net.Listen("tcp", s.opt.Listen)
	if errors.Is(err, syscall.EADDRINUSE) {
		return fmt.Errorf("something is already listening on %s, most likely another phoned; stop that one first (Ctrl-C where it runs, your apps keep going)", s.opt.Listen)
	}
	if err != nil {
		return err
	}
	s.syncGateway()
	go s.hub.run()
	go notify.New(s.sup.Store).Run()
	go sched.New(s.sup.Store, s.sup).Run()

	at := ln.Addr().(*net.TCPAddr)
	if err := s.noteAddress(at); err != nil {
		log.Print(err)
	}
	s.welcome(os.Stdout, at)
	go s.afterStart(before) // now that apps can find out where phoned is
	srv := &http.Server{Handler: s.routes(), ReadHeaderTimeout: 20 * time.Second}
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()
	for {
		select {
		case err := <-failed:
			return err
		case f := <-s.onMain:
			f()
		}
	}
}

// noteAddress writes down how apps on this machine can reach the server.
func (s *Server) noteAddress(at *net.TCPAddr) error {
	host := at.IP.String()
	if at.IP.IsUnspecified() {
		host = "127.0.0.1"
	}
	return config.WriteJSON(config.ListenFile(), config.Listening{Host: host, Port: at.Port, Apps: s.opt.AppPorts})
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

func (s *Server) welcome(w io.Writer, a *net.TCPAddr) {
	url := func(ip net.IP) string {
		return fmt.Sprintf("http://%s/#t=%s", net.JoinHostPort(ip.String(), strconv.Itoa(a.Port)), s.token)
	}
	here, others := a.IP, []reach(nil)
	switch {
	case a.IP.IsUnspecified():
		here, others = net.IPv4(127, 0, 0, 1), reachable()
	case !a.IP.IsLoopback():
		others = []reach{{ip: a.IP}}
	}
	fmt.Fprintf(w, "\n  phoned %s is up. On this machine, open:\n    %s\n", s.opt.Version, url(here))
	if len(others) > 0 {
		fmt.Fprintln(w, "  From another device, open or scan:")
		for _, o := range others {
			fmt.Fprintln(w, "    "+url(o.ip)+o.note)
		}
		if qr, err := qrcode.New(url(others[0].ip), qrcode.Low); err == nil {
			fmt.Fprintln(w, qr.ToSmallString(false))
		}
	} else if a.IP.IsLoopback() {
		fmt.Fprintln(w, "  Only this machine can connect. For your other devices, start it with")
		fmt.Fprintf(w, "    phoned serve --listen 0.0.0.0:%d\n", a.Port)
	}
	fmt.Fprintf(w, "  Web apps open on ports %d-%d of the same address.\n", s.opt.AppPorts[0], s.opt.AppPorts[1])
	fmt.Fprintf(w, "  Whoever has that link controls this machine. The token is in %s\n\n", config.TokenFile())
}

type reach struct {
	ip   net.IP
	note string
}

// reachable lists this machine's addresses, the most useful first: the one
// on a Tailscale network, which works from anywhere, then the one that
// leads to the local network.
func reachable() (out []reach) {
	add := func(ip net.IP, note string) {
		known := slices.ContainsFunc(out, func(o reach) bool { return o.ip.Equal(ip) })
		if ip = ip.To4(); ip != nil && !known && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
			out = append(out, reach{ip, note})
		}
	}
	// Which address would the kernel use to get there? Nothing is sent.
	// Unlike listing the interfaces, every version of Android allows this.
	from := func(there string) net.IP {
		c, err := net.Dial("udp4", there)
		if err != nil {
			return nil
		}
		defer c.Close()
		return c.LocalAddr().(*net.UDPAddr).IP
	}
	local := from("192.0.2.1:9")
	if tail := from("100.100.100.100:53"); tail != nil && !tail.Equal(local) && tailnet.Contains(tail) {
		add(tail, "  (Tailscale, from anywhere)")
	}
	add(local, "")
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			add(n.IP, "")
		}
	}
	return out
}

var tailnet = net.IPNet{IP: net.IPv4(100, 64, 0, 0).To4(), Mask: net.CIDRMask(10, 32)}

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
