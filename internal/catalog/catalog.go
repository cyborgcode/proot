// Package catalog is the app store: one folder per app, holding app.json
// (what it is and how to run it), install.sh (how to get it) and whatever files
// of its own the app needs. Those under
// apps/ come with phoned. People can put more in ~/.phoned/store, which is
// also how to try an app before sharing it; see docs/store-apps.md.
//
// Install scripts run as the user, in a visible terminal, after prelude.sh.
// Everything an app needs goes into $APP_DIR; downloads are pinned to a
// version and a checksum.
package catalog

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"phoned/internal/config"
	"phoned/internal/gateway"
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

	// Folder is where one of the user's own apps comes from, and Problem
	// what keeps it from being installed.
	Folder  string `json:"folder,omitempty"`
	Problem string `json:"problem,omitempty"`

	Script string `json:"-"`

	files fs.FS // the app's folder
}

// CopyFiles puts what else is in the app's folder into dir, where install.sh
// and the app itself find it.
func (e Entry) CopyFiles(dir string) error {
	list, err := fs.ReadDir(e.files, ".")
	if err != nil {
		return err
	}
	for _, f := range list {
		if name := f.Name(); f.Type().IsRegular() && name != "app.json" && name != "install.sh" && !strings.HasPrefix(name, ".") {
			b, err := fs.ReadFile(e.files, name)
			if err != nil {
				return err
			}
			// A new file, since the app may be running the old one.
			to := filepath.Join(dir, name)
			os.Remove(to)
			if err := os.WriteFile(to, b, 0o700); err != nil {
				return err
			}
		}
	}
	return nil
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

var builtIn = load()

// All returns the store's apps in display order, the user's own last.
func All() []Entry {
	mine := own()
	list := slices.DeleteFunc(slices.Clone(builtIn), func(e Entry) bool { return index(mine, e.ID) >= 0 })
	return append(list, mine...)
}

// Get finds an app. One of the user's own replaces a built-in one with the
// same id, so that changes to those can be tried as well.
func Get(id string) (Entry, bool) {
	if !state.ValidID(id) {
		return Entry{}, false
	}
	if e, ok := ownEntry(id); ok {
		return e, true
	}
	if i := index(builtIn, id); i >= 0 {
		return builtIn[i], true
	}
	return Entry{}, false
}

func index(list []Entry, id string) int {
	return slices.IndexFunc(list, func(e Entry) bool { return e.ID == id })
}

// load panics on a malformed entry: they're compiled in, so that is a bug
// the tests catch, not something to handle at run time.
func load() []Entry {
	apps, err := fs.Sub(files, "apps")
	if err != nil {
		panic(err)
	}
	dirs, err := fs.ReadDir(apps, ".")
	if err != nil {
		panic(err)
	}
	var list []Entry
	for _, d := range dirs {
		e, err := read(apps, d.Name())
		if err != nil {
			panic(fmt.Sprintf("store app %s: %v", d.Name(), err))
		}
		list = append(list, e)
	}
	slices.SortStableFunc(list, func(a, b Entry) int { return a.Order - b.Order })
	return list
}

// own reads the user's own apps, afresh each time: they're being worked on.
func own() []Entry {
	dirs, _ := os.ReadDir(config.StoreDir()) // usually there is none
	var list []Entry
	for _, d := range dirs {
		if e, ok := ownEntry(d.Name()); ok && !strings.HasPrefix(d.Name(), ".") {
			list = append(list, e)
		}
	}
	return list
}

// ownEntry reads one of the user's own apps. If something is wrong with it,
// it says so in Problem, for whoever is writing it to see in the store.
func ownEntry(id string) (Entry, bool) {
	e, err := read(os.DirFS(config.StoreDir()), id)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return e, false // some other file or folder
	}
	if err == nil {
		err = e.check()
	}
	if err != nil {
		e.Problem = err.Error()
	}
	if e.Name == "" {
		e.Name = id
	}
	if e.Version == "" {
		e.Version = "1"
	}
	e.Folder = filepath.Join(config.StoreDir(), id)
	return e, true
}

// read makes an entry from the folder id in dir.
func read(dir fs.FS, id string) (Entry, error) {
	e := Entry{ID: id}
	about, err := fs.ReadFile(dir, id+"/app.json")
	if err != nil {
		return e, err
	}
	d := json.NewDecoder(bytes.NewReader(about))
	d.DisallowUnknownFields() // most likely a typo
	if err := d.Decode(&e); err != nil {
		return Entry{ID: id}, explain(err, about)
	}
	e.ID = id
	if e.files, err = fs.Sub(dir, id); err != nil {
		return e, err
	}
	script, err := fs.ReadFile(dir, id+"/install.sh")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return e, err
	}
	prelude, err := files.ReadFile("prelude.sh")
	e.Script = string(prelude) + "\n" + string(script)
	return e, err
}

// explain words a mistake in app.json for people who don't know Go.
func explain(err error, about []byte) error {
	line := func(offset int64) int {
		return 1 + bytes.Count(about[:min(max(offset-1, 0), int64(len(about)))], []byte("\n"))
	}
	var syntax *json.SyntaxError
	var kind *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax):
		return fmt.Errorf("app.json, line %d: %v", line(syntax.Offset), syntax)
	case errors.As(err, &kind):
		return fmt.Errorf("app.json, line %d: %q can't be a %s", line(kind.Offset), kind.Field, kind.Value)
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return errors.New("app.json isn't complete: something is missing at the end")
	}
	return fmt.Errorf("app.json: %s", strings.TrimPrefix(err.Error(), "json: "))
}

// check reports what would keep the app from working.
func (e Entry) check() error {
	if !state.ValidID(e.ID) {
		return errors.New("the name of its folder may only have small letters, digits and dashes")
	}
	app := e.App(e.ID)
	if err := app.Check(); err != nil {
		return err
	}
	return gateway.Check(app)
}
