// Package config resolves phoned's on-disk layout.
//
//	~/.phoned/
//	  token              bearer token for the web UI/API
//	  apps.json          app definitions (the only file a user should hand-edit)
//	  config.json        settings
//	  listen.json        where `phoned serve` answers, for apps that need to know
//	  state/<id>.json    runtime state, written only by the `phoned run` wrapper
//	  state/<id>.crash   last ~200 pane lines captured on a non-zero exit
//	  state/<id>.stopped flag: user asked for this app to stay down
//	  state/<id>.restart flag: relaunch as soon as the app exits
//	  apps/<id>/         files of an app installed from the store ($APP_DIR)
//	  store/<id>/        the user's own store apps: app.json and install.sh
//	  run/<id>.sock      private socket for an app's web page ($APP_SOCK)
//	  runtime/           language runtimes shared by store apps
package config

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// SessionName is the tmux session managed app windows are created in.
const SessionName = "phoned"

func Dir() string {
	if d := os.Getenv("PHONED_DIR"); d != "" {
		return d
	}
	return filepath.Join(Home(), ".phoned")
}

// Home is the user's home directory, "." when it can't be determined.
func Home() string {
	if home, err := os.UserHomeDir(); err == nil {
		return home
	}
	return "."
}

func AppsFile() string             { return filepath.Join(Dir(), "apps.json") }
func SettingsFile() string         { return filepath.Join(Dir(), "config.json") }
func ListenFile() string           { return filepath.Join(Dir(), "listen.json") }
func TokenFile() string            { return filepath.Join(Dir(), "token") }
func StateDir() string             { return filepath.Join(Dir(), "state") }
func StateFile(id string) string   { return filepath.Join(StateDir(), id+".json") }
func CrashFile(id string) string   { return filepath.Join(StateDir(), id+".crash") }
func StoppedFlag(id string) string { return filepath.Join(StateDir(), id+".stopped") }
func RestartFlag(id string) string { return filepath.Join(StateDir(), id+".restart") }
func AppDir(id string) string      { return filepath.Join(Dir(), "apps", id) }
func StoreDir() string             { return filepath.Join(Dir(), "store") }
func StoreCopy(id string) string   { return filepath.Join(AppDir(id), ".store.json") }
func InstallMark(id string) string { return filepath.Join(AppDir(id), ".installed") }
func EnvFile(id string) string     { return filepath.Join(AppDir(id), ".env.sh") }
func RunDir() string               { return filepath.Join(Dir(), "run") }
func SockFile(id string) string    { return filepath.Join(RunDir(), id+".sock") }
func RuntimeDir() string           { return filepath.Join(Dir(), "runtime") }

func EnsureDirs() error {
	for _, d := range []string{Dir(), StateDir(), RunDir()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	return nil
}

// Listening is where `phoned serve` can be reached from this machine.
type Listening struct {
	Host string `json:"host"`
	Port int    `json:"port"`
	Apps [2]int `json:"apps"` // the range of ports for the pages of web apps
}

// ReadListening returns what the last `phoned serve` wrote down.
func ReadListening() (l Listening, err error) {
	b, err := os.ReadFile(ListenFile())
	if err == nil {
		err = json.Unmarshal(b, &l)
	}
	return l, err
}

// WriteJSON replaces a file in one step, so that nobody ever reads half of it.
func WriteJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*") // only for this user
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(append(b, '\n'))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
