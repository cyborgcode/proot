package server

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/gorilla/websocket"

	"phoned/internal/update"
)

// updater is what the Software part of the settings shows.
type updater struct {
	sync.Mutex
	exe     string // read at the start: later it may be a deleted file's name
	sources []string
	exec    func(exe string, args, env []string) error

	latest  update.Release
	checked time.Time
	busy    string // "", downloading or restarting
	part    float64
	err     string
}

// beforeEnv tells the phoned that takes over which version it takes over from.
const beforeEnv = "PHONED_BEFORE"

func newUpdater() (*updater, error) {
	exe, err := os.Executable()
	return &updater{exe: exe, sources: update.Sources()}, err
}

type updateInfo struct {
	Version string `json:"version"`
	Latest  string `json:"latest,omitempty"`
	Newer   bool   `json:"newer"`
	Busy    string `json:"busy,omitempty"`
	Percent int    `json:"percent"`
	Error   string `json:"error,omitempty"`
}

func (s *Server) updateInfo() updateInfo {
	u := s.up
	u.Lock()
	defer u.Unlock()
	return updateInfo{Version: s.opt.Version, Latest: u.latest.Version, Busy: u.busy, Percent: int(u.part * 100), Error: u.err,
		Newer: u.latest.Version != "" && update.Newer(u.latest.Version, s.opt.Version)}
}

func (s *Server) handleGetUpdate(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.updateInfo())
}

// handleCheckUpdate looks for a newer version, unless it did so just now.
func (s *Server) handleCheckUpdate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Again bool `json:"again"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	u := s.up
	u.Lock()
	skip := u.busy != "" || !req.Again && time.Since(u.checked) < 10*time.Minute
	u.Unlock()
	if !skip {
		latest, err := update.Latest(r.Context(), u.sources)
		u.Lock()
		if err != nil {
			u.err = err.Error()
		} else {
			u.latest, u.checked, u.err = latest, time.Now(), ""
		}
		u.Unlock()
	}
	writeJSON(w, 200, s.updateInfo())
}

// handleUpdate starts the update and answers right away. It goes on without
// the browser, whose connection may be the slowest part of it all.
func (s *Server) handleUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.updateInfo().Newer {
		writeErr(w, 409, errors.New("there's no newer version"))
		return
	}
	u := s.up
	u.Lock()
	if u.busy != "" {
		u.Unlock()
		ok(w)
		return
	}
	u.busy, u.part, u.err = "downloading", 0, ""
	latest := u.latest
	u.Unlock()
	go func() {
		err := update.Install(context.Background(), latest, u.exe, func(part float64) {
			u.Lock()
			u.part = part
			u.Unlock()
		})
		if err != nil {
			u.Lock()
			u.busy, u.err = "", err.Error()
			u.Unlock()
			return
		}
		s.restart()
	}()
	ok(w)
}

func (s *Server) handleRestart(w http.ResponseWriter, r *http.Request) {
	s.up.Lock()
	busy := s.up.busy
	if busy == "" {
		s.up.busy, s.up.err = "restarting", ""
	}
	s.up.Unlock()
	if busy == "downloading" {
		writeErr(w, 409, errors.New("an update is on its way, and phoned restarts when it's here"))
		return
	}
	ok(w)
	if busy == "" {
		go s.restart()
	}
}

// restart makes this process run the program from the start, in the version
// that's on disk now. It stays the same process in the same terminal with the
// same options, so whatever started phoned doesn't notice. The apps don't
// either: they belong to tmux.
func (s *Server) restart() {
	u := s.up
	u.Lock()
	u.busy = "restarting"
	u.Unlock()
	time.Sleep(700 * time.Millisecond) // for the answer, and for pages to see it
	s.terms.closeAll()
	os.Setenv(beforeEnv, s.opt.Version)
	err := u.exec(u.exe, os.Args, os.Environ())
	os.Unsetenv(beforeEnv)
	log.Print("restarting: ", err) // only if it didn't work
	u.Lock()
	u.busy, u.err = "", "phoned couldn't restart: "+err.Error()
	u.Unlock()
}

func (s *Server) execOnMain(exe string, args, env []string) error {
	failed := make(chan error)
	s.onMain <- func() {
		err := syscall.Exec(exe, args, env)
		go func() { failed <- err }()
	}
	return <-failed
}

// afterStart does what's due once the server answers: starting apps after a
// boot, or, if phoned took over from another version, restarting the apps
// that are a part of it and updating those that this version has newer ones of.
func (s *Server) afterStart(before string) {
	var err error
	switch before {
	case "":
		_, err = s.sup.Boot()
	case s.opt.Version:
	default:
		err = s.sup.RestartOwn()
		go s.sup.UpdateApps()
	}
	if err != nil {
		log.Print("starting apps: ", err)
	}
	s.changed()
}

// terms are the open terminals. Each has a tmux client that phoned started;
// they have to be gone before it restarts, or nobody would clear them away.
type terms struct {
	mu    sync.Mutex
	conns map[*websocket.Conn]bool
	all   sync.WaitGroup
	shut  bool
}

// add registers a terminal and returns the function to call when it's gone.
func (t *terms) add(c *websocket.Conn) func() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.shut {
		c.Close()
		return func() {}
	}
	if t.conns == nil {
		t.conns = map[*websocket.Conn]bool{}
	}
	t.conns[c] = true
	t.all.Add(1)
	return func() {
		t.mu.Lock()
		delete(t.conns, c)
		t.mu.Unlock()
		t.all.Done()
	}
}

func (t *terms) closeAll() {
	t.mu.Lock()
	t.shut = true
	for c := range t.conns {
		c.Close()
	}
	t.mu.Unlock()
	done := make(chan struct{})
	go func() { t.all.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
	t.mu.Lock()
	t.shut = false
	t.mu.Unlock()
}
