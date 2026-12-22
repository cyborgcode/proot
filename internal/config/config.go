// Package config resolves phoned's on-disk layout.
//
//	~/.phoned/
//	  token              bearer token for the web UI/API
//	  apps.json          app definitions (the only file a user should hand-edit)
//	  config.json        settings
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
