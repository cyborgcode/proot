// Package supervisor is the agent-side brain: it turns app definitions and
// what the wrappers recorded into statuses, and implements install, start,
// stop, restart and delete on top of tmux.
package supervisor

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"phoned/internal/catalog"
	"phoned/internal/config"
	"phoned/internal/procstat"
	"phoned/internal/sched"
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
	Boot        bool   `json:"boot,omitempty"`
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
	locks   sync.Map // app id -> *sync.Mutex

	// Columns is how wide terminals are on the screen that connected last,
	// if known. New windows start out that wide: when a window gets narrower
	// later, its long lines wrap and tmux moves the first ones out of sight.
	Columns atomic.Int32

	// LookAgain is how often UpdateApps looks whether a terminal was closed.
	LookAgain time.Duration
}

func New() (*Supervisor, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return &Supervisor{Store: state.NewStore(), exe: exe, sampler: procstat.NewSampler(), LookAgain: 20 * time.Second}, nil
}

// lock makes requests for one app take effect one after the other, so the
// last one wins. It returns the function that unlocks.
func (s *Supervisor) lock(id string) func() {
	v, _ := s.locks.LoadOrStore(id, new(sync.Mutex))
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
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
		Cmd: app.Cmd, Cwd: app.Cwd, Autorestart: app.Autorestart, Boot: app.Boot, Schedule: app.Schedule,
		Web: app.Web, Path: app.Path, Catalog: app.Catalog,
		Status: live.Status, HasWindow: live.Wrapper,
	}
	if e, ok := catalog.Get(app.Catalog); ok && e.Problem == "" && live.Status != state.StatusInstalling {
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
		if s, err := sched.Parse(app); err == nil {
			next := s.Next(time.Now())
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

// Start starts an app and returns once it's on its way. If it's running
// already there is nothing to do.
func (s *Supervisor) Start(id string) error { return s.begin(id, false) }

// Boot starts the apps chosen for that, and returns their ids. It's for when
// phoned itself starts. If any app is running, then only phoned was restarted,
// and whatever is stopped was stopped by its owner.
func (s *Supervisor) Boot() ([]string, error) {
	views, err := s.Views()
	if err != nil {
		return nil, err
	}
	for _, v := range views {
		if v.HasWindow {
			return nil, nil
		}
	}
	var started []string
	var failed []error
	for _, v := range views {
		if !v.Boot || v.Status == state.StatusNotInstalled || v.Status == state.StatusInstallFailed {
			continue
		}
		if err := s.Start(v.ID); err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", v.Name, err))
			continue
		}
		started = append(started, v.ID)
	}
	return started, errors.Join(failed...)
}

// RestartOwn restarts the running apps that are a part of phoned itself, like
// Online, so that they run the version that's installed now.
func (s *Supervisor) RestartOwn() error {
	views, err := s.Views()
	if err != nil {
		return err
	}
	var failed []error
	for _, v := range views {
		if v.Catalog != "" && v.Status == state.StatusRunning && strings.Contains(v.Cmd, "$PHONED") {
			if err := s.Restart(v.ID); err != nil {
				failed = append(failed, fmt.Errorf("%s: %w", v.Name, err))
			}
		}
	}
	return errors.Join(failed...)
}

// Restart starts an app over, whatever it is doing.
func (s *Supervisor) Restart(id string) error { return s.begin(id, true) }

func (s *Supervisor) begin(id string, again bool) error {
	defer s.lock(id)()
	app, live, err := s.Get(id)
	if err != nil {
		return err
	}
	switch live.Status {
	case state.StatusRunning:
		if !again && !state.IsStopped(id) { // or it's on its way out
			return nil
		}
	case state.StatusInstalling:
		return fmt.Errorf("%s is still installing", app.Name)
	case state.StatusNotInstalled, state.StatusInstallFailed:
		return fmt.Errorf("%s isn't installed", app.Name)
	}
	state.SetRestart(id)
	state.SetStopped(id, false)
	if !live.Wrapper || live.Run.Proto < state.WrapperProto || live.Run.Phase != "" {
		return s.launch(app, live)
	}
	syscall.Kill(live.Run.WrapperPID, syscall.SIGUSR1)
	if live.Child {
		// It may take its time to finish; no need to wait for that here.
		go func() {
			live.Run.Procs().Terminate(5 * time.Second)
			if s.awaitRun(live) {
				return
			}
			if state.TakeRestart(id) { // its window closed before it saw the request
				s.begin(id, false)
			}
		}()
		return nil
	}
	if s.awaitRun(live) {
		return nil
	}
	return s.launch(app, state.Inspect(app))
}

// awaitRun waits until the wrapper has started something after what it was
// doing in was. It returns false if the wrapper goes away or takes longer
// than it could need to clear up after the last run.
func (s *Supervisor) awaitRun(was state.Live) bool {
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if rs, _ := state.ReadRunState(was.Run.ID); rs == nil || !rs.StartedAt.Equal(was.Run.StartedAt) {
			return true
		}
		if !procstat.Alive(was.Run.WrapperPID, was.Run.WrapperStart) {
			return false
		}
	}
	return false
}

// Install adds a store app (or updates it, keeping its settings) and runs
// its install script. It returns the app's id.
func (s *Supervisor) Install(catalogID string) (string, error) {
	entry, ok := catalog.Get(catalogID)
	switch {
	case !ok:
		return "", fmt.Errorf("%q is not in the store", catalogID)
	case entry.Problem != "":
		return "", errors.New(entry.Problem)
	}
	defer s.lock("store/" + entry.ID)()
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
	defer s.lock(id)()
	app, live, err := s.Get(id)
	if err != nil {
		return "", err
	}
	if live.Status == state.StatusInstalling {
		return id, nil
	}
	// An update replaces files under a running app; stop it first.
	if live.Child {
		state.SetStopped(id, true)
		live.Run.Procs().Terminate(8 * time.Second)
	}
	state.SetStopped(id, false)
	if err := s.follow(id, entry); err != nil {
		return "", err
	}
	return id, s.launch(app, live, "--install")
}

// UpdateApps updates every app of which the store has a newer version, one
// after the other, and starts those again that were running. An open terminal
// program is somebody's work, so it's updated when it was closed. Installers
// that may ask something are left to the owner. It returns when all is done.
func (s *Supervisor) UpdateApps() {
	asks := os.Geteuid() != 0 && exec.Command("sudo", "-n", "true").Run() != nil // for the password
	tried := map[string]bool{}
	for {
		views, err := s.Views()
		if err != nil {
			log.Print("updating the apps: ", err)
			return
		}
		later := false
		for _, v := range views {
			e, _ := catalog.Get(v.Catalog)
			if !v.Update || tried[v.ID] || asks || e.Interactive {
				continue
			}
			_, live, err := s.Get(v.ID) // the others may have taken a while
			if err != nil {
				continue
			}
			if v.Kind == state.KindTerminal && live.Child {
				later = true
				continue
			}
			tried[v.ID] = true
			if err := s.updateApp(v, live.Child); err != nil {
				log.Printf("updating %s: %v", v.Name, err)
			}
		}
		if !later {
			return
		}
		time.Sleep(s.LookAgain)
	}
}

func (s *Supervisor) updateApp(v AppView, running bool) error {
	if _, err := s.Install(v.Catalog); err != nil {
		return err
	}
	for {
		app, live, err := s.Get(v.ID)
		if err != nil {
			return err // removed meanwhile
		}
		if live.Status == state.StatusInstalling {
			time.Sleep(300 * time.Millisecond)
			continue
		}
		if !app.Installed() {
			return errors.New("the installer failed")
		}
		if running {
			return s.Start(v.ID)
		}
		return nil
	}
}

// follow gives an app the definition the store has now, because a new
// version may need to be started differently. What the user changed stays:
// that is whatever differs from the store's last definition, kept in a file.
func (s *Supervisor) follow(id string, entry catalog.Entry) error {
	now := entry.App(id)
	var last state.App
	b, err := os.ReadFile(config.StoreCopy(id))
	known := err == nil && json.Unmarshal(b, &last) == nil
	_, err = s.Store.Update(id, func(a *state.App) error {
		if !known { // installed by an early 0.5: at least it has to run
			last = now
			last.Kind, last.Cmd, last.Web, last.Path = a.Kind, a.Cmd, a.Web, a.Path
		}
		for _, f := range []struct {
			is        *string
			last, now string
		}{
			{&a.Name, last.Name, now.Name}, {&a.Icon, last.Icon, now.Icon}, {&a.Color, last.Color, now.Color},
			{&a.Kind, last.Kind, now.Kind}, {&a.Cmd, last.Cmd, now.Cmd}, {&a.Web, last.Web, now.Web},
			{&a.Path, last.Path, now.Path}, {&a.Autorestart, last.Autorestart, now.Autorestart},
		} {
			if *f.is == f.last {
				*f.is = f.now
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if b, err = json.Marshal(now); err != nil {
		return err
	}
	if err := os.MkdirAll(config.AppDir(id), 0o700); err != nil {
		return err
	}
	return os.WriteFile(config.StoreCopy(id), b, 0o600)
}

func newSecret() (string, error) {
	b := make([]byte, 16)
	_, err := rand.Read(b)
	return hex.EncodeToString(b), err
}

// launch opens a window with a fresh wrapper, replacing whatever is left of
// the previous one.
func (s *Supervisor) launch(app state.App, live state.Live, flags ...string) error {
	closeWindow(live)
	if live.Run != nil {
		// Anything that survived would run the app twice.
		live.Run.Procs().Terminate(2 * time.Second)
	}
	state.TakeRestart(app.ID)
	// --dir pins the wrapper to the agent's state directory: the window
	// inherits env from the tmux server, which may have been started by a
	// user shell with a different (or no) PHONED_DIR.
	cmd := append([]string{s.exe, "run", "--id", app.ID, "--dir", config.Dir()}, flags...)
	if n := s.Columns.Load(); n > 0 {
		cmd = append(cmd, "--cols", strconv.Itoa(int(n)))
	}
	last, _ := state.ReadRunState(app.ID)
	if _, err := tmuxctl.NewWindow(config.SessionName, app.ID, config.Home(), cmd); err != nil {
		return err
	}
	// Return once the wrapper has reported in, so that callers never see
	// the state from before the launch.
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if rs, _ := state.ReadRunState(app.ID); rs != nil && (last == nil || !rs.StartedAt.Equal(last.StartedAt)) {
			break
		}
	}
	return nil
}

// closeWindow closes an app's window and waits for its wrapper to be gone:
// it records its state on the way out, which mustn't land on top of
// whatever comes next.
func closeWindow(live state.Live) {
	if !live.Wrapper {
		return
	}
	tmuxctl.KillWindow(live.Run.WindowID)
	old := []procstat.Proc{{PID: live.Run.WrapperPID, Start: live.Run.WrapperStart}}
	for end := time.Now().Add(1500 * time.Millisecond); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if !procstat.AnyAlive(old) {
			return
		}
	}
	syscall.Kill(live.Run.WrapperPID, syscall.SIGKILL)
}

// Stop terminates the app and everything it started, and flags it to stay
// down. The wrapper stays, showing the output.
func (s *Supervisor) Stop(id string) error {
	defer s.lock(id)()
	if _, _, err := s.Get(id); err != nil {
		return err
	}
	// Flag first, look second: the wrapper records a new process first and
	// looks at the flag second, so one that is just being launched can't
	// be missed by both.
	if err := state.SetStopped(id, true); err != nil {
		return err
	}
	state.TakeRestart(id)
	_, live, err := s.Get(id)
	if live.Child {
		go live.Run.Procs().Terminate(5 * time.Second)
	} else if live.Wrapper && live.Run.Proto >= state.WrapperProto {
		syscall.Kill(live.Run.WrapperPID, syscall.SIGUSR1) // it may be about to restart
	}
	return err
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
	live.Run.Procs().Signal(sig)
	return nil
}

// Delete stops the app, closes its window, and removes its definition and
// state. For store apps that includes the installed files; anything the
// user made lives outside of them.
func (s *Supervisor) Delete(id string) error {
	defer s.lock(id)()
	app, live, err := s.Get(id)
	if err != nil {
		return err
	}
	if live.Run != nil {
		state.SetStopped(id, true)
		live.Run.Procs().Terminate(3 * time.Second)
	}
	closeWindow(live)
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
