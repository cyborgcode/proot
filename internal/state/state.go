// Package state owns phoned's two persistence surfaces: the app
// definitions in apps.json and the per-app runtime state files.
//
// Write discipline (this is what keeps the design race-free):
//   - apps.json is written only by the agent (API), read by the wrapper.
//   - state/<id>.json is written only by the wrapper, read by the agent.
//   - the flags .stopped and .restart, and SIGUSR1 for "look at them now",
//     are how the agent talks to the wrapper.
//
// All writes are atomic (temp file + rename).
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"phoned/internal/config"
	"phoned/internal/procstat"
)

// App kinds decide what tapping the icon does.
const (
	KindWeb      = "web"      // opens the app's web page
	KindTerminal = "terminal" // opens the program in a terminal, closes with it
	KindService  = "service"  // runs in the background; opening shows its output
)

// App is a user-defined program phoned manages.
type App struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Kind        string            `json:"kind,omitempty"`
	Icon        string            `json:"icon,omitempty"`  // glyph name or emoji
	Color       string            `json:"color,omitempty"` // #rrggbb
	Cmd         string            `json:"cmd"`             // run via `sh -c`
	Cwd         string            `json:"cwd,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	Autorestart string            `json:"autorestart"` // "off" | "on-crash" | "always"
	// Schedule is an optional 5-field cron expression; the agent starts
	// the app at each firing if it isn't already running.
	Schedule string `json:"schedule,omitempty"`
	// Zone is the time zone Schedule was written in, like Europe/Paris.
	// Without one it's the server's, which in proot-distro is always UTC.
	Zone string `json:"zone,omitempty"`
	// Web is where the app's own web server listens: a port ("3000"), a
	// URL on this machine, or "unix:/path/to.sock". $VARS are expanded.
	Web  string `json:"web,omitempty"`
	Path string `json:"path,omitempty"` // page to open, default "/"
	// GatePort is the port phoned publishes the app's page on.
	GatePort int `json:"gate_port,omitempty"`
	// Catalog is the store entry this app was installed from.
	Catalog string `json:"catalog,omitempty"`
	// Secret is random per app and handed to it as $APP_SECRET, so its
	// local web server can refuse everyone but phoned.
	Secret string `json:"secret,omitempty"`
}

var validColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// Check reports what's missing from a definition or wrong with it.
func (a App) Check() error {
	switch {
	case a.Name == "" || a.Cmd == "":
		return errors.New("an app needs a name and a command")
	case len(a.Name) > 80:
		return errors.New("that name is too long")
	case a.Autorestart != "off" && a.Autorestart != "on-crash" && a.Autorestart != "always":
		return errors.New("autorestart must be off, on-crash, or always")
	case a.Kind != "" && a.Kind != KindWeb && a.Kind != KindTerminal && a.Kind != KindService:
		return errors.New("kind must be web, terminal, or service")
	case a.Kind == KindWeb && a.Web == "":
		return errors.New("a web app needs the port its page is on")
	case a.Color != "" && !validColor.MatchString(a.Color):
		return errors.New("color must look like #3366ff")
	}
	for k := range a.Env {
		if k == "" || strings.ContainsAny(k, "= \x00") {
			return fmt.Errorf("%q is not a valid variable name", k)
		}
	}
	return nil
}

// EffectiveKind fills in the kind for definitions that predate it.
func (a App) EffectiveKind() string {
	switch {
	case a.Kind != "":
		return a.Kind
	case a.Web != "":
		return KindWeb
	}
	return KindService
}

// Vars are the variables phoned gives an app, both in its environment and
// in its Web address.
func (a App) Vars() map[string]string {
	v := map[string]string{
		"APP_ID":         a.ID,
		"APP_DIR":        config.AppDir(a.ID),
		"APP_SOCK":       config.SockFile(a.ID),
		"APP_SECRET":     a.Secret,
		"PHONED_RUNTIME": config.RuntimeDir(),
	}
	if _, err := strconv.ParseUint(a.Web, 10, 16); err == nil {
		v["PORT"] = a.Web
	}
	return v
}

// Installed reports whether the app's files are in place. Apps that don't
// come from the store have nothing to install.
func (a App) Installed() bool {
	if a.Catalog == "" {
		return true
	}
	_, err := os.Stat(config.InstallMark(a.ID))
	return err == nil
}

// InstalledVersion is the store version that was installed, "" if none.
func (a App) InstalledVersion() string {
	b, _ := os.ReadFile(config.InstallMark(a.ID))
	return strings.TrimSpace(string(b))
}

// Settings is the agent-wide configuration in ~/.phoned/config.json.
type Settings struct {
	// Name is what the home screen calls this machine, instead of its
	// hostname.
	Name string `json:"name,omitempty"`
	// NtfyTopic is a full ntfy publish URL (e.g. https://ntfy.sh/my-alerts).
	// Empty disables crash notifications.
	NtfyTopic string `json:"ntfy_topic,omitempty"`
	Wallpaper string `json:"wallpaper,omitempty"`
	// Home is the order of app ids on the home screen. Apps missing from
	// it are shown at the end.
	Home []string `json:"home,omitempty"`
}

var settingsMu sync.Mutex

func LoadSettings() (Settings, error) {
	var st Settings
	b, err := os.ReadFile(config.SettingsFile())
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, fmt.Errorf("config.json is corrupt: %w", err)
	}
	return st, nil
}

// UpdateSettings applies fn to the stored settings.
func UpdateSettings(fn func(*Settings)) (Settings, error) {
	settingsMu.Lock()
	defer settingsMu.Unlock()
	st, err := LoadSettings()
	if err != nil {
		return st, err
	}
	fn(&st)
	return st, writeJSONAtomic(config.SettingsFile(), st)
}

// WrapperProto is bumped when the agent starts relying on wrapper behavior
// older wrappers (still running across an upgrade) don't have.
const WrapperProto = 3

// PhaseInstall marks a run that is the store's install script, not the app.
const PhaseInstall = "install"

// RunState is written by the wrapper as the app runs. One file per app.
type RunState struct {
	ID           string     `json:"id"`
	Proto        int        `json:"proto"`
	Phase        string     `json:"phase,omitempty"`
	PID          int        `json:"pid"` // wrapper's child (the actual app)
	PIDStart     uint64     `json:"pid_start,omitempty"`
	WrapperPID   int        `json:"wrapper_pid"`
	WrapperStart uint64     `json:"wrapper_start,omitempty"`
	WindowID     string     `json:"window_id"` // tmux @n
	PaneID       string     `json:"pane_id"`   // tmux %n
	StartedAt    time.Time  `json:"started_at"`
	EndedAt      *time.Time `json:"ended_at,omitempty"`
	ExitCode     *int       `json:"exit_code,omitempty"`
	Signal       string     `json:"signal,omitempty"`
	// Closed means the app didn't end by itself: its window was taken away,
	// as happens to everything at once when the machine shuts down.
	Closed bool `json:"closed,omitempty"`
	// Stopped means a person ended it. Unlike the flag, which is a request,
	// this stays true when the app is about to be started again.
	Stopped bool `json:"stopped,omitempty"`
	// Restarts counts automatic restarts since a person last started it.
	Restarts int  `json:"restarts,omitempty"`
	Breaker  bool `json:"breaker,omitempty"` // crash loop: wrapper gave up
}

// Procs is what this run consists of, for signalling it.
func (rs *RunState) Procs() procstat.Run {
	return procstat.Run{Root: rs.PID, Start: rs.PIDStart, Wrapper: rs.WrapperPID}
}

var validID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// SlugID derives a filesystem/tmux-safe id from a display name.
func SlugID(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	s = regexp.MustCompile(`[^a-z0-9_-]+`).ReplaceAllString(s, "-")
	s = strings.Trim(s, "-_")
	if len(s) > 40 {
		s = s[:40]
	}
	if s == "" {
		s = fmt.Sprintf("app-%d", time.Now().Unix()%100000)
	}
	return s
}

func ValidID(id string) bool { return validID.MatchString(id) }

// Store is the apps.json accessor. Safe for concurrent use within one process.
type Store struct {
	mu sync.Mutex
}

func NewStore() *Store { return &Store{} }

func (s *Store) Load() ([]App, error) {
	b, err := os.ReadFile(config.AppsFile())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var apps []App
	if err := json.Unmarshal(b, &apps); err != nil {
		return nil, fmt.Errorf("apps.json is corrupt: %w", err)
	}
	return apps, nil
}

func (s *Store) Get(id string) (App, bool, error) {
	apps, err := s.Load()
	if err != nil {
		return App{}, false, err
	}
	for _, a := range apps {
		if a.ID == id {
			return a, true, nil
		}
	}
	return App{}, false, nil
}

// Upsert adds or replaces an app definition.
func (s *Store) Upsert(app App) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	apps, err := s.Load()
	if err != nil {
		return err
	}
	replaced := false
	for i := range apps {
		if apps[i].ID == app.ID {
			apps[i] = app
			replaced = true
			break
		}
	}
	if !replaced {
		apps = append(apps, app)
	}
	sort.Slice(apps, func(i, j int) bool { return apps[i].ID < apps[j].ID })
	return writeJSONAtomic(config.AppsFile(), apps)
}

// Update applies fn to a stored app. fn may veto by returning an error.
func (s *Store) Update(id string, fn func(*App) error) (App, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	apps, err := s.Load()
	if err != nil {
		return App{}, err
	}
	for i := range apps {
		if apps[i].ID == id {
			if err := fn(&apps[i]); err != nil {
				return App{}, err
			}
			return apps[i], writeJSONAtomic(config.AppsFile(), apps)
		}
	}
	return App{}, fmt.Errorf("no such app: %s", id)
}

func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	apps, err := s.Load()
	if err != nil {
		return err
	}
	out := apps[:0]
	for _, a := range apps {
		if a.ID != id {
			out = append(out, a)
		}
	}
	return writeJSONAtomic(config.AppsFile(), out)
}

// --- runtime state files ---

func ReadRunState(id string) (*RunState, error) {
	b, err := os.ReadFile(config.StateFile(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rs RunState
	if err := json.Unmarshal(b, &rs); err != nil {
		return nil, err
	}
	return &rs, nil
}

func WriteRunState(rs *RunState) error {
	return writeJSONAtomic(config.StateFile(rs.ID), rs)
}

func RemoveRunState(id string) {
	os.Remove(config.StateFile(id))
	os.Remove(config.CrashFile(id))
	os.Remove(config.StoppedFlag(id))
	os.Remove(config.RestartFlag(id))
}

// The two flags are requests to the wrapper. It reads .stopped before
// .restart, so to turn a stop into a start, set the second and then clear
// the first: at no point do they add up to "it ended by itself".

// SetStopped asks for the app to stay down.
func SetStopped(id string, stopped bool) error {
	return setFlag(config.StoppedFlag(id), stopped)
}

func IsStopped(id string) bool {
	_, err := os.Stat(config.StoppedFlag(id))
	return err == nil
}

// SetRestart asks for a new run: as soon as the current one ends, or right
// away if there is none. The next run to start fulfils it.
func SetRestart(id string) error { return setFlag(config.RestartFlag(id), true) }

// TakeRestart consumes the request for a new run, if there is one.
func TakeRestart(id string) bool { return os.Remove(config.RestartFlag(id)) == nil }

func setFlag(path string, on bool) error {
	if on {
		return os.WriteFile(path, nil, 0o600)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func writeJSONAtomic(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(b, '\n'))
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
