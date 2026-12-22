// Package catalog is the app store: one folder per app under apps/, holding
// app.json (what it is and how to run it) and install.sh (how to get it).
//
// Install scripts run as the user, in a visible terminal, after prelude.sh.
// Everything an app needs goes into $APP_DIR; downloads are pinned to a
// version and a checksum.
package catalog

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"sort"

	"phoned/internal/state"
)

//go:embed prelude.sh apps
var files embed.FS

// Entry is one app in the store.
type Entry struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Version  string   `json:"version"`
	Category string   `json:"category"`
	Tagline  string   `json:"tagline"`
	About    string   `json:"about"`
	Notes    []string `json:"notes,omitempty"`
	Size     string   `json:"size"` // rough disk use once installed
	Homepage string   `json:"homepage"`
	// Experimental, if set, says what hasn't been verified.
	Experimental string `json:"experimental,omitempty"`
	// Keeps tells what survives uninstalling, for the confirmation.
	Keeps string `json:"keeps,omitempty"`
	// Interactive installers ask questions, so their terminal is shown.
	Interactive bool `json:"interactive,omitempty"`
	// Order sorts the store; lower comes first.
	Order int `json:"order"`

	Icon        string `json:"icon"`
	Color       string `json:"color"`
	Kind        string `json:"kind"`
	Cmd         string `json:"cmd"`
	Web         string `json:"web,omitempty"`
	Path        string `json:"path,omitempty"`
	Autorestart string `json:"autorestart,omitempty"`

	Script string `json:"-"`
}

// App is the definition a fresh install starts from.
func (e Entry) App(id string) state.App {
	restart := e.Autorestart
	if restart == "" {
		restart = "off"
	}
	return state.App{
		ID: id, Name: e.Name, Kind: e.Kind, Icon: e.Icon, Color: e.Color,
		Cmd: e.Cmd, Web: e.Web, Path: e.Path, Autorestart: restart, Catalog: e.ID,
	}
}

var all, byID = load()

// All returns the store's apps in display order.
func All() []Entry { return all }

func Get(id string) (Entry, bool) { e, ok := byID[id]; return e, ok }

// load panics on a malformed entry: they're compiled in, so that is a bug
// the tests catch, not something to handle at run time.
func load() ([]Entry, map[string]Entry) {
	prelude, err := files.ReadFile("prelude.sh")
	if err != nil {
		panic(err)
	}
	dirs, err := fs.ReadDir(files, "apps")
	if err != nil {
		panic(err)
	}
	var list []Entry
	index := map[string]Entry{}
	for _, d := range dirs {
		var e Entry
		b, err := files.ReadFile("apps/" + d.Name() + "/app.json")
		if err == nil {
			err = json.Unmarshal(b, &e)
		}
		if err != nil {
			panic(fmt.Sprintf("store app %s: %v", d.Name(), err))
		}
		script, err := files.ReadFile("apps/" + d.Name() + "/install.sh")
		if err != nil {
			panic(fmt.Sprintf("store app %s: %v", d.Name(), err))
		}
		e.ID = d.Name()
		e.Script = string(prelude) + "\n" + string(script)
		list = append(list, e)
		index[e.ID] = e
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].Order < list[j].Order })
	return list, index
}
