// Package supervisor is the agent-side brain: it turns app definitions and
// what the wrappers recorded into statuses, and implements install, start,
// stop, restart and delete on top of tmux.
package supervisor

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/robfig/cron/v3"

	"phoned/internal/catalog"
	"phoned/internal/config"
	"phoned/internal/procstat"
	"phoned/internal/state"
	"phoned/internal/tmuxctl"
)

// AppView is an app as the UI sees it. It changes only when something
// happened, so unchanged views never need to be sent twice: anything that
// moves by itself (CPU, last line of output) is in Stats.
type AppView struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Icon        string `json:"icon,omitempty"`
	Color       string `json:"color,omitempty"`
	Cmd         string `json:"cmd"`
	Cwd         string `json:"cwd,omitempty"`
	Autorestart string `json:"autorestart"`
	Schedule    string `json:"schedule,omitempty"`
	Web         string `json:"web,omitempty"`
	Path        string `json:"path,omitempty"`
	Catalog     string `json:"catalog,omitempty"`
	Update      bool   `json:"update,omitempty"` // the store has a newer version

	Status    string     `json:"status"`
	HasWindow bool       `json:"has_window"` // there is a terminal to look at
	StartedAt *time.Time `json:"started_at,omitempty"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	ExitCode  *int       `json:"exit_code,omitempty"`
	Signal    string     `json:"signal,omitempty"`
	Restarts  int        `json:"restarts,omitempty"`
	HasLog    bool       `json:"has_crash_log,omitempty"`
	NextRun   *time.Time `json:"next_run,omitempty"`
}

// Stats are an app's live numbers.
type Stats struct {
	CPU  float64 `json:"cpu"`
	Mem  int64   `json:"mem"`
	Line string  `json:"line,omitempty"`
}

type Supervisor struct {
	Store   *state.Store
	exe     string // path to the phoned binary, for wrapper invocations
	sampler *procstat.Sampler
	start   sync.Mutex // one launch at a time, or two could race to run one app
}

func New() (*Supervisor, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return &Supervisor{Store: state.NewStore(), exe: exe, sampler: procstat.NewSampler()}, nil
}

// Views describes every app.
func (s *Supervisor) Views() ([]AppView, error) {
	apps, err := s.Store.Load()
	if err != nil {
		return nil, err
	}
	views := make([]AppView, 0, len(apps))
	for _, app := range apps {
		views = append(views, view(app, state.Inspect(app)))
	}
	return views, nil
}

func view(app state.App, live state.Live) AppView {
	v := AppView{
		ID: app.ID, Name: app.Name, Kind: app.EffectiveKind(), Icon: app.Icon, Color: app.Color,
		Cmd: app.Cmd, Cwd: app.Cwd, Autorestart: app.Autorestart, Schedule: app.Schedule,
		Web: app.Web, Path: app.Path, Catalog: app.Catalog,
		Status: live.Status, HasWindow: live.Wrapper,
	}
	if e, ok := catalog.Get(app.Catalog); ok && live.Status != state.StatusInstalling {
		have := app.InstalledVersion()
		v.Update = have != "" && have != e.Version
	}
	if rs := live.Run; rs != nil {
		v.StartedAt, v.EndedAt = &rs.StartedAt, rs.EndedAt
		v.ExitCode, v.Signal, v.Restarts = rs.ExitCode, rs.Signal, rs.Restarts
		_, err := os.Stat(config.CrashFile(app.ID))
		v.HasLog = err == nil
	}
	if app.Schedule != "" {
		if sched, err := cronParser.Parse(app.Schedule); err == nil {
			next := sched.Next(time.Now())
			v.NextRun = &next
		}
	}
	return v
}

// Stats samples every live app: one pass over /proc and one tmux call.
func (s *Supervisor) Stats() map[string]Stats {
	apps, err := s.Store.Load()
	if err != nil {
		return nil
	}
	var pids []int
	var panes []string
	lives := map[string]*state.RunState{}
	for _, app := range apps {
		live := state.Inspect(app)
		if live.Child {
			pids = append(pids, live.Run.PID)
		}
		if live.Wrapper {
			panes = append(panes, live.Run.PaneID)
		}
		if live.Child || live.Wrapper {
			lives[app.ID] = live.Run
		}
	}
	usage := s.sampler.Sample(pids)
	lines := tmuxctl.LastLines(panes)
	out := make(map[string]Stats, len(lives))
	for id, rs := range lives {
		u := usage[rs.PID]
		out[id] = Stats{
			CPU:  float64(int(u.CPUPercent*10)) / 10,
			Mem:  u.MemBytes,
			Line: lines[rs.PaneID],
		}
	}
	return out
}

// cronParser accepts standard 5-field cron expressions.
var cronParser = cron.NewParser(
	cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// ValidateSchedule reports whether expr is an acceptable app schedule.
func ValidateSchedule(expr string) error {
	_, err := cronParser.Parse(expr)
	return err
}

// Get returns an app and its state.
func (s *Supervisor) Get(id string) (state.App, state.Live, error) {
	app, ok, err := s.Store.Get(id)
	if err == nil && !ok {
		err = fmt.Errorf("no such app: %s", id)
	}
	if err != nil {
		return app, state.Live{}, err
	}
	return app, state.Inspect(app), nil
}

// Start launches an app, or un-pauses a wrapper sitting at its prompt.
// Starting a running app is a no-op.
func (s *Supervisor) Start(id string) error {
	s.start.Lock()
	defer s.start.Unlock()
	app, live, err := s.Get(id)
	if err != nil {
		return err
	}
	switch live.Status {
	case state.StatusRunning:
		return nil
	case state.StatusInstalling:
		return fmt.Errorf("%s is still installing", app.Name)
	case state.StatusNotInstalled, state.StatusInstallFailed:
		return fmt.Errorf("%s isn't installed", app.Name)
	}
	state.SetStopped(id, false)
	if live.Wrapper && live.Run.Proto >= state.WrapperProto && live.Run.Phase == "" {
		return syscall.Kill(live.Run.WrapperPID, syscall.SIGUSR1)
	}
	return s.launch(app, live)
}

// Install adds a store app (or updates it, keeping its settings) and runs
// its install script. It returns the app's id.
func (s *Supervisor) Install(catalogID string) (string, error) {
	entry, ok := catalog.Get(catalogID)
	if !ok {
		return "", fmt.Errorf("%q is not in the store", catalogID)
	}
	s.start.Lock()
	defer s.start.Unlock()
	apps, err := s.Store.Load()
	if err != nil {
		return "", err
	}
	id, taken := "", map[string]bool{}
	for _, a := range apps {
		taken[a.ID] = true
		if a.Catalog == entry.ID {
			id = a.ID
		}
	}
	if id == "" {
		id = entry.ID
		for n := 2; taken[id]; n++ {
			id = fmt.Sprintf("%s-%d", entry.ID, n)
		}
		app := entry.App(id)
		if app.Secret, err = newSecret(); err != nil {
			return "", err
		}
		if err := s.Store.Upsert(app); err != nil {
			return "", err
		}
	}
	app, live, err := s.Get(id)
	if err != nil {
		return "", err
	}
	if live.Status == state.StatusInstalling {
		return id, nil
	}
	// An update replaces files under a running app; stop it first.
	if live.Child {
		s.terminate(app, live, 8*time.Second)
	}
	return id, s.launch(app, live, "--install")
}

func newSecret() (string, error) {
	b := make([]byte, 16)
	_, err := rand.Read(b)
	return hex.EncodeToString(b), err
}

// launch opens a window with a fresh wrapper, replacing whatever is left of
// the previous one.
func (s *Supervisor) launch(app state.App, live state.Live, flags ...string) error {
	if live.Child {
		// Survivors of a dead tmux would run the app twice.
		procstat.Signal(procstat.Tree(live.Run.PID), syscall.SIGKILL)
	}
	if live.Wrapper {
		tmuxctl.KillWindow(live.Run.WindowID)
		// It writes its last state on the way out; don't let that land on
		// top of the new one's.
		old := []procstat.Proc{{PID: live.Run.WrapperPID, Start: live.Run.WrapperStart}}
		for end := time.Now().Add(1500 * time.Millisecond); procstat.AnyAlive(old); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				procstat.Signal(old, syscall.SIGKILL)
				break
			}
		}
	}
	state.TakeRestart(app.ID)
	// --dir pins the wrapper to the agent's state directory: the window
	// inherits env from the tmux server, which may have been started by a
	// user shell with a different (or no) PHONED_DIR.
	cmd := append([]string{s.exe, "run", "--id", app.ID, "--dir", config.Dir()}, flags...)
	began := time.Now()
	if _, err := tmuxctl.NewWindow(config.SessionName, app.ID, config.Home(), cmd); err != nil {
		return err
	}
	// Return once the wrapper has reported in, so that callers never see
	// the state from before the launch.
	for time.Since(began) < 3*time.Second {
		if rs, _ := state.ReadRunState(app.ID); rs != nil && rs.StartedAt.After(began) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	return nil
}

// Stop terminates the app and everything it started, and flags it to stay
// down. The wrapper stays, showing the output.
func (s *Supervisor) Stop(id string) error {
	app, live, err := s.Get(id)
	if err != nil {
		return err
	}
	if err := state.SetStopped(id, true); err != nil {
		return err
	}
	if live.Child {
		go s.terminate(app, live, 5*time.Second)
	}
	return nil
}

// Restart relaunches an app; a stopped one simply starts.
func (s *Supervisor) Restart(id string) error {
	app, live, err := s.Get(id)
	if err != nil {
		return err
	}
	if !live.Child || live.Run.Phase == state.PhaseInstall {
		return s.Start(id)
	}
	state.SetStopped(id, false)
	if live.Run.Proto < state.WrapperProto || !live.Wrapper {
		return s.launch(app, live)
	}
	if err := state.SetRestart(id); err != nil {
		return err
	}
	go s.terminate(app, live, 5*time.Second)
	return nil
}

// terminate asks an app's process tree to exit and kills what's left after
// grace. The tree is captured up front: once the root exits its children
// are reparented and couldn't be found any more.
func (s *Supervisor) terminate(app state.App, live state.Live, grace time.Duration) {
	tree := procstat.Tree(live.Run.PID)
	procstat.Signal(tree, syscall.SIGTERM)
	for end := time.Now().Add(grace); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if !procstat.AnyAlive(tree) {
			return
		}
	}
	procstat.Signal(tree, syscall.SIGKILL)
}

// SendSignal delivers a signal to the running app's process tree.
func (s *Supervisor) SendSignal(id string, sig syscall.Signal) error {
	_, live, err := s.Get(id)
	if err != nil {
		return err
	}
	if !live.Child {
		return fmt.Errorf("app %s is not running", id)
	}
	procstat.Signal(procstat.Tree(live.Run.PID), sig)
	return nil
}

// Delete stops the app, closes its window, and removes its definition and
// state. For store apps that includes the installed files; anything the
// user made lives outside of them.
func (s *Supervisor) Delete(id string) error {
	s.start.Lock()
	defer s.start.Unlock()
	app, live, err := s.Get(id)
	if err != nil {
		return err
	}
	if live.Child {
		s.terminate(app, live, 3*time.Second)
	}
	if live.Wrapper {
		tmuxctl.KillWindow(live.Run.WindowID)
	}
	if err := s.Store.Delete(id); err != nil {
		return err
	}
	state.RemoveRunState(id)
	os.Remove(config.SockFile(id))
	if app.Catalog != "" && state.ValidID(id) {
		return os.RemoveAll(config.AppDir(id))
	}
	return nil
}

// ErrNoWindow means an app has no terminal to show.
var ErrNoWindow = errors.New("this app has no open terminal")

// Window returns the tmux window an app runs in, waiting briefly for one
// that is just being launched.
func (s *Supervisor) Window(id string) (string, error) {
	for end := time.Now().Add(6 * time.Second); ; time.Sleep(40 * time.Millisecond) {
		_, live, err := s.Get(id)
		if err != nil {
			return "", err
		}
		if live.Wrapper && tmuxctl.ValidWindow(live.Run.WindowID) {
			return live.Run.WindowID, nil
		}
		if time.Now().After(end) {
			return "", ErrNoWindow
		}
	}
}
