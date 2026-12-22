package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"syscall"
	"time"

	"phoned/internal/catalog"
	"phoned/internal/config"
	"phoned/internal/gateway"
	"phoned/internal/state"
	"phoned/internal/supervisor"
	"phoned/internal/tmuxctl"
)

var (
	errBadWindow = errors.New("no such window")
	validColor   = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
)

// changed publishes the result of an action to every open home screen.
func (s *Server) changed() { s.hub.Kick() }

// place puts a new app at the end of the home screen. Without a stored
// position it would land wherever its name sorts and push others around.
func (s *Server) place(id string) {
	apps, err := s.sup.Store.Load()
	if err != nil {
		return
	}
	state.UpdateSettings(func(st *state.Settings) {
		known := map[string]bool{}
		for _, h := range st.Home {
			known[h] = true
		}
		for _, a := range apps {
			if a.ID != id && !known[a.ID] {
				st.Home = append(st.Home, a.ID)
			}
		}
		if !known[id] {
			st.Home = append(st.Home, id)
		}
	})
}

func ok(w http.ResponseWriter) { writeJSON(w, 200, map[string]bool{"ok": true}) }

// --- apps ---

// appFields are the parts of an app its owner can set. Pointers tell "leave
// it" from "clear it".
type appFields struct {
	Name        *string            `json:"name"`
	Kind        *string            `json:"kind"`
	Icon        *string            `json:"icon"`
	Color       *string            `json:"color"`
	Cmd         *string            `json:"cmd"`
	Cwd         *string            `json:"cwd"`
	Env         *map[string]string `json:"env"`
	Autorestart *string            `json:"autorestart"`
	Schedule    *string            `json:"schedule"`
	Web         *string            `json:"web"`
	Path        *string            `json:"path"`
}

// apply sets the given fields and checks that the result makes sense.
func (f appFields) apply(a *state.App) error {
	for _, p := range []struct {
		from *string
		to   *string
	}{{f.Name, &a.Name}, {f.Kind, &a.Kind}, {f.Icon, &a.Icon}, {f.Color, &a.Color}, {f.Cmd, &a.Cmd},
		{f.Cwd, &a.Cwd}, {f.Autorestart, &a.Autorestart}, {f.Schedule, &a.Schedule}, {f.Web, &a.Web}, {f.Path, &a.Path}} {
		if p.from != nil {
			*p.to = strings.TrimSpace(*p.from)
		}
	}
	if f.Env != nil {
		a.Env = *f.Env
	}
	if a.Autorestart == "" {
		a.Autorestart = "off"
	}
	switch {
	case a.Name == "" || a.Cmd == "":
		return errors.New("an app needs a name and a command")
	case len(a.Name) > 80:
		return errors.New("that name is too long")
	case a.Autorestart != "off" && a.Autorestart != "on-crash" && a.Autorestart != "always":
		return errors.New("autorestart must be off, on-crash, or always")
	case a.Kind != "" && a.Kind != state.KindWeb && a.Kind != state.KindTerminal && a.Kind != state.KindService:
		return errors.New("kind must be web, terminal, or service")
	case a.Kind == state.KindWeb && a.Web == "":
		return errors.New("a web app needs the port its page is on")
	case a.Color != "" && !validColor.MatchString(a.Color):
		return errors.New("color must look like #3366ff")
	}
	for k := range a.Env {
		if k == "" || strings.ContainsAny(k, "= \x00") {
			return fmt.Errorf("%q is not a valid variable name", k)
		}
	}
	if a.Schedule != "" {
		if err := supervisor.ValidateSchedule(a.Schedule); err != nil {
			return fmt.Errorf("bad schedule: %w", err)
		}
	}
	return gateway.Check(*a)
}

func (s *Server) handleCreateApp(w http.ResponseWriter, r *http.Request) {
	var req struct {
		appFields
		Start *bool `json:"start"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	s.create(w, req.appFields, req.Start == nil || *req.Start, nil)
}

// create stores a new app and optionally starts it, running before (if any)
// in between.
func (s *Server) create(w http.ResponseWriter, f appFields, start bool, before func() error) {
	var app state.App
	if err := f.apply(&app); err != nil {
		writeErr(w, 400, err)
		return
	}
	app.ID = state.SlugID(app.Name)
	if _, exists, _ := s.sup.Store.Get(app.ID); exists {
		writeErr(w, 409, fmt.Errorf("there already is an app called %q", app.Name))
		return
	}
	if err := s.sup.Store.Upsert(app); err != nil {
		writeErr(w, 500, err)
		return
	}
	s.place(app.ID)
	defer s.changed()
	if start {
		if before != nil {
			if err := before(); err != nil {
				writeErr(w, 500, err)
				return
			}
		}
		if err := s.sup.Start(app.ID); err != nil {
			writeErr(w, 500, fmt.Errorf("saved, but it didn't start: %w", err))
			return
		}
	}
	writeJSON(w, 201, app)
}

func (s *Server) handleGetApp(w http.ResponseWriter, r *http.Request) {
	app, _, err := s.sup.Get(r.PathValue("id"))
	if err != nil {
		writeErr(w, 404, err)
		return
	}
	writeJSON(w, 200, app)
}

func (s *Server) handlePatchApp(w http.ResponseWriter, r *http.Request) {
	var f appFields
	if !readJSON(w, r, &f) {
		return
	}
	id := r.PathValue("id")
	if _, _, err := s.sup.Get(id); err != nil {
		writeErr(w, 404, err)
		return
	}
	app, err := s.sup.Store.Update(id, f.apply)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	s.changed()
	writeJSON(w, 200, app)
}

func (s *Server) handleDeleteApp(w http.ResponseWriter, r *http.Request) {
	if err := s.sup.Delete(r.PathValue("id")); err != nil {
		writeErr(w, 500, err)
		return
	}
	s.changed()
	ok(w)
}

func (s *Server) handleAction(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Action string `json:"action"`
		Signal string `json:"signal"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	var err error
	switch req.Action {
	case "start":
		err = s.sup.Start(id)
	case "stop":
		err = s.sup.Stop(id)
	case "restart":
		err = s.sup.Restart(id)
	case "signal":
		sig, known := map[string]syscall.Signal{
			"INT": syscall.SIGINT, "TERM": syscall.SIGTERM,
			"HUP": syscall.SIGHUP, "KILL": syscall.SIGKILL,
			"USR1": syscall.SIGUSR1, "USR2": syscall.SIGUSR2,
		}[strings.TrimPrefix(req.Signal, "SIG")]
		if !known {
			writeErr(w, 400, fmt.Errorf("unsupported signal %q", req.Signal))
			return
		}
		err = s.sup.SendSignal(id, sig)
	default:
		writeErr(w, 400, fmt.Errorf("unknown action %q", req.Action))
		return
	}
	if err != nil {
		writeErr(w, 409, err)
		return
	}
	s.changed()
	ok(w)
}

// handleOpen gets an app ready to be looked at: starts it if needed and, for
// web apps, waits until its page answers and issues a ticket for it.
func (s *Server) handleOpen(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.sup.Start(id); err != nil {
		writeErr(w, 409, err)
		return
	}
	s.changed()
	app, _, err := s.sup.Get(id)
	if err != nil {
		writeErr(w, 404, err)
		return
	}
	if app.EffectiveKind() != state.KindWeb {
		ok(w)
		return
	}
	port, err := s.gate.Publish(app)
	if err != nil {
		writeErr(w, 409, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	ready := false
	for began := time.Now(); !ready && ctx.Err() == nil; {
		if ready = gateway.Ready(ctx, app); ready {
			break
		}
		// Don't keep waiting for something that has already given up.
		if _, live, _ := s.sup.Get(id); live.Status != state.StatusRunning && time.Since(began) > 2*time.Second {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(150 * time.Millisecond):
		}
	}
	res := map[string]any{"ready": ready, "port": port}
	if ready {
		if res["ticket"], err = s.gate.Ticket(id); err != nil {
			writeErr(w, 500, err)
			return
		}
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleCrashLog(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !state.ValidID(id) {
		writeErr(w, 400, errors.New("bad id"))
		return
	}
	b, err := os.ReadFile(config.CrashFile(id))
	if err != nil {
		writeErr(w, 404, errors.New("nothing was recorded"))
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}

func (s *Server) handleRestartKilled(w http.ResponseWriter, r *http.Request) {
	views, err := s.sup.Views()
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	restarted := []string{}
	for _, v := range views {
		if v.Status == state.StatusKilled && s.sup.Start(v.ID) == nil {
			restarted = append(restarted, v.ID)
		}
	}
	s.changed()
	writeJSON(w, 200, map[string]any{"restarted": restarted})
}

// --- store ---

func (s *Server) handleStore(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"apps": catalog.All()})
}

func (s *Server) handleInstall(w http.ResponseWriter, r *http.Request) {
	id, err := s.sup.Install(r.PathValue("id"))
	if err != nil {
		writeErr(w, 409, err)
		return
	}
	s.place(id)
	s.changed()
	// Anyone but root may be asked for a password by sudo.
	entry, _ := catalog.Get(r.PathValue("id"))
	writeJSON(w, 201, map[string]any{"id": id, "interactive": entry.Interactive || os.Geteuid() != 0})
}

// --- terminal windows ---

func (s *Server) handleNewWindow(w http.ResponseWriter, r *http.Request) {
	id, err := tmuxctl.NewWindow(config.SessionName, "", config.Home(), nil)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	s.changed()
	writeJSON(w, 201, map[string]string{"id": id})
}

// freeWindow finds a window that isn't an app's. App windows are only ever
// closed through the app, or its state would be lost.
func (s *Server) freeWindow(id string) (tmuxctl.Window, error) {
	wins, err := s.freeWindows()
	if err != nil {
		return tmuxctl.Window{}, err
	}
	for _, win := range wins {
		if win.ID == id {
			return win, nil
		}
	}
	return tmuxctl.Window{}, errBadWindow
}

func (s *Server) handleKillWindow(w http.ResponseWriter, r *http.Request) {
	win, err := s.freeWindow(r.PathValue("id"))
	if err == nil {
		err = tmuxctl.KillWindow(win.ID)
	}
	if err != nil {
		writeErr(w, 404, err)
		return
	}
	s.changed()
	ok(w)
}

// handleAdopt turns a window into an app. A running process can't be moved
// into the wrapper, so this saves a definition and, with takeover (the
// default), closes the window and runs the command again as an app.
func (s *Server) handleAdopt(w http.ResponseWriter, r *http.Request) {
	var req struct {
		appFields
		Takeover *bool `json:"takeover"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	win, err := s.freeWindow(r.PathValue("id"))
	if err != nil {
		writeErr(w, 404, err)
		return
	}
	// Close first so the old and new copies never run at the same time.
	s.create(w, req.appFields, req.Takeover == nil || *req.Takeover,
		func() error { return tmuxctl.KillWindow(win.ID) })
}

// --- settings ---

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := state.LoadSettings()
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, settings)
}

func (s *Server) handlePatchSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		NtfyTopic *string   `json:"ntfy_topic"`
		Wallpaper *string   `json:"wallpaper"`
		Home      *[]string `json:"home"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Wallpaper != nil && !state.ValidID(*req.Wallpaper) {
		writeErr(w, 400, errors.New("unknown wallpaper"))
		return
	}
	settings, err := state.UpdateSettings(func(st *state.Settings) {
		if req.NtfyTopic != nil {
			t := strings.TrimSpace(*req.NtfyTopic)
			if t != "" && !strings.HasPrefix(t, "http://") && !strings.HasPrefix(t, "https://") {
				t = "https://ntfy.sh/" + t // bare topic name → default server
			}
			st.NtfyTopic = t
		}
		if req.Wallpaper != nil {
			st.Wallpaper = *req.Wallpaper
		}
		if req.Home != nil {
			st.Home = *req.Home
		}
	})
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	s.changed()
	writeJSON(w, 200, settings)
}
