package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/sys/unix"

	"phoned/internal/config"
	"phoned/internal/state"
	"phoned/internal/supervisor"
	"phoned/internal/tmuxctl"
)

// hub keeps every open home screen up to date. All of them share one
// watcher, which sleeps when nobody is connected, notices changes by
// looking at two directories' timestamps, and sends only what differs from
// last time. tmux is consulted only while someone looks at a screen that
// needs it.
type hub struct {
	srv  *Server
	kick chan struct{} // something changed: look now
	wake chan struct{} // the first client arrived

	mu      sync.Mutex
	clients map[*client]bool
	state   []byte // last state message, for new clients
}

type client struct {
	send                chan []byte
	sys, stats, windows bool // which extra feeds this client is showing
}

const (
	lookEvery    = 250 * time.Millisecond
	recheckEvery = 2 * time.Second // for deaths that leave no trace
	statsEvery   = 2 * time.Second
	windowsEvery = 3 * time.Second
	sysEvery     = 5 * time.Second
)

func newHub(s *Server) *hub {
	return &hub{srv: s, kick: make(chan struct{}, 1), wake: make(chan struct{}, 1), clients: map[*client]bool{}}
}

// Kick makes a change show up right away instead of at the next look.
func (h *hub) Kick() {
	select {
	case h.kick <- struct{}{}:
	default:
	}
}

func (h *hub) add(c *client) {
	h.mu.Lock()
	h.clients[c] = true
	if h.state != nil {
		c.send <- h.state
	}
	h.mu.Unlock()
	select {
	case h.wake <- struct{}{}:
	default:
	}
	h.Kick()
}

func (h *hub) remove(c *client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.clients[c] {
		delete(h.clients, c)
		close(c.send)
	}
}

// wants reports how many clients are connected and what they need.
func (h *hub) wants() (n int, sys, stats, windows bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		sys = sys || c.sys
		stats = stats || c.stats
		windows = windows || c.windows
	}
	return len(h.clients), sys, stats, windows
}

// broadcast sends msg to the clients that want it. A client too slow to
// keep up is dropped; it reconnects and starts from the current state.
func (h *hub) broadcast(msg []byte, to func(*client) bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		if to != nil && !to(c) {
			continue
		}
		select {
		case c.send <- msg:
		default:
			delete(h.clients, c)
			close(c.send)
		}
	}
}

func (h *hub) run() {
	tick := time.NewTicker(lookEvery)
	defer tick.Stop()
	var checked, measured, sampled, listed time.Time
	var stamp [2]time.Time
	var lastWindows []byte
	for {
		if n, _, _, _ := h.wants(); n == 0 {
			<-h.wake
			lastWindows = nil
			continue
		}
		forced := false
		select {
		case <-h.kick:
			forced = true
		case <-tick.C:
		}
		// Only now: the kick may be from somebody who wants more.
		_, sys, stats, windows := h.wants()
		// Every write is a rename into one of these directories, which
		// updates its timestamp: two cheap calls instead of reading it all.
		now := [2]time.Time{modTime(config.StateDir()), modTime(config.Dir())}
		if now[1] != stamp[1] {
			h.srv.syncGateway()
		}
		if forced || now != stamp || time.Since(checked) >= recheckEvery {
			stamp, checked = now, time.Now()
			if msg := h.srv.stateMessage(); msg != nil && !bytes.Equal(msg, h.state) {
				h.mu.Lock()
				h.state = msg
				h.mu.Unlock()
				h.broadcast(msg, nil)
			}
		}
		if sys && (forced || time.Since(measured) >= sysEvery) {
			measured = time.Now()
			h.broadcast(message("sys", map[string]any{"sys": systemStats()}),
				func(c *client) bool { return c.sys && !c.stats })
		}
		if stats && (forced || time.Since(sampled) >= statsEvery) {
			sampled = time.Now()
			h.broadcast(message("stats", map[string]any{"apps": h.srv.sup.Stats(), "sys": systemStats()}),
				func(c *client) bool { return c.stats })
		}
		if windows && (forced || time.Since(listed) >= windowsEvery) {
			listed = time.Now()
			if wins, err := h.srv.freeWindows(); err != nil {
				lastWindows = nil // whoever asked is still waiting
			} else if msg := message("windows", map[string]any{"list": wins}); forced || !bytes.Equal(msg, lastWindows) {
				lastWindows = msg
				h.broadcast(msg, func(c *client) bool { return c.windows })
			}
		}
	}
}

// onAndroid is true in Termux and in distros running inside it.
var onAndroid = os.Getenv("ANDROID_ROOT") != "" || modTime("/system/build.prop") != time.Time{}

func modTime(path string) time.Time {
	fi, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}

func message(kind string, v map[string]any) []byte {
	v["t"] = kind
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

func (s *Server) stateMessage() []byte {
	views, err := s.sup.Views()
	if err != nil {
		return message("error", map[string]any{"error": err.Error()})
	}
	settings, err := state.LoadSettings()
	if err != nil {
		return message("error", map[string]any{"error": err.Error()})
	}
	return message("state", map[string]any{
		"apps": views, "settings": settings, "page": s.assets.version(),
		"host": map[string]any{"name": hostName(settings), "version": s.opt.Version, "arch": runtime.GOARCH, "android": onAndroid},
	})
}

// hostName is what to call this machine. In proot-distro the hostname is
// always localhost, which tells you nothing.
func hostName(settings state.Settings) string {
	host, _ := os.Hostname()
	switch {
	case settings.Name != "":
		return settings.Name
	case host != "" && host != "localhost":
		return host
	case onAndroid:
		return "My phone"
	}
	return "My server"
}

// freeWindows lists the tmux windows that don't belong to an app: shells
// opened in the Terminal app and anything the user started by hand.
func (s *Server) freeWindows() ([]tmuxctl.Window, error) {
	wins, err := tmuxctl.ListWindows()
	if err != nil {
		return nil, err
	}
	apps, err := s.sup.Store.Load()
	if err != nil {
		return nil, err
	}
	owned := map[string]bool{}
	for _, a := range apps {
		if l := state.Inspect(a); l.Wrapper {
			owned[l.Run.WindowID] = true
		}
	}
	free := []tmuxctl.Window{}
	for _, w := range wins {
		if !owned[w.ID] {
			free = append(free, w)
		}
	}
	return free, nil
}

// system describes the machine itself.
type system struct {
	Cores     int   `json:"cores"`
	MemTotal  int64 `json:"mem_total"`
	MemFree   int64 `json:"mem_free"`
	DiskTotal int64 `json:"disk_total"`
	DiskFree  int64 `json:"disk_free"`
	Battery   *int  `json:"battery,omitempty"` // percent, where Android lets us read it
	Charging  bool  `json:"charging,omitempty"`
}

func systemStats() system {
	s := system{Cores: runtime.NumCPU()}
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Fields(line)
			if len(f) < 2 {
				continue
			}
			kb, _ := strconv.ParseInt(f[1], 10, 64)
			switch f[0] {
			case "MemTotal:":
				s.MemTotal = kb << 10
			case "MemAvailable:":
				s.MemFree = kb << 10
			}
		}
	}
	var fs unix.Statfs_t
	if unix.Statfs(config.Dir(), &fs) == nil {
		s.DiskTotal = int64(fs.Blocks) * int64(fs.Bsize)
		s.DiskFree = int64(fs.Bavail) * int64(fs.Bsize)
	}
	const battery = "/sys/class/power_supply/battery/"
	if b, err := os.ReadFile(battery + "capacity"); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
			s.Battery = &n
			st, _ := os.ReadFile(battery + "status")
			s.Charging = strings.HasPrefix(string(st), "Charging") || strings.HasPrefix(string(st), "Full")
		}
	}
	return s
}

// A connection that stays silent this long is dead: phones change networks
// without telling anyone.
const silence = 45 * time.Second

// handleEvents streams state to one home screen.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetReadLimit(4096)
	if n, _ := strconv.Atoi(r.URL.Query().Get("cols")); n >= 20 && n <= 500 {
		s.sup.Columns.Store(int32(n))
	}
	c := &client{send: make(chan []byte, 32)}
	s.hub.add(c)
	defer s.hub.remove(c)

	pong := make(chan []byte, 4)
	go func() {
		defer conn.Close()
		for {
			var msg []byte
			var ok bool
			select {
			case msg, ok = <-c.send:
				if !ok {
					return
				}
			case msg = <-pong:
			}
			conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
			conn.EnableWriteCompression(len(msg) > 512)
			if conn.WriteMessage(websocket.TextMessage, msg) != nil {
				return
			}
		}
	}()
	for {
		conn.SetReadDeadline(time.Now().Add(silence))
		var m struct {
			T       string          `json:"t"`
			N       json.RawMessage `json:"n"`
			Sys     bool            `json:"sys"`
			Stats   bool            `json:"stats"`
			Windows bool            `json:"windows"`
		}
		if conn.ReadJSON(&m) != nil {
			return
		}
		switch m.T {
		case "ping":
			select {
			case pong <- message("pong", map[string]any{"n": m.N}):
			default:
			}
		case "want":
			s.hub.mu.Lock()
			more := (m.Sys && !c.sys) || (m.Stats && !c.stats) || (m.Windows && !c.windows)
			c.sys, c.stats, c.windows = m.Sys, m.Stats, m.Windows
			s.hub.mu.Unlock()
			if more {
				s.hub.Kick()
			}
		}
	}
}

// handleStatus is everything at once, for scripts.
func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	views, err := s.sup.Views()
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	wins, err := s.freeWindows()
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	type full struct {
		supervisor.AppView
		supervisor.Stats
	}
	stats := s.sup.Stats()
	apps := make([]full, 0, len(views))
	for _, v := range views {
		apps = append(apps, full{v, stats[v.ID]})
	}
	writeJSON(w, 200, map[string]any{"apps": apps, "windows": wins, "sys": systemStats(), "version": s.opt.Version})
}
