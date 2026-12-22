package catalog

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"phoned/internal/gateway"
	"phoned/internal/state"
)

// Every app in the store has to be complete: people see all of this.
func TestEntries(t *testing.T) {
	ui, err := os.ReadFile("../../web/js/core.js")
	if err != nil {
		t.Fatal(err)
	}
	if len(All()) == 0 {
		t.Fatal("the store is empty")
	}
	for _, e := range All() {
		for field, v := range map[string]string{"name": e.Name, "version": e.Version, "category": e.Category, "tagline": e.Tagline,
			"about": e.About, "size": e.Size, "homepage": e.Homepage, "cmd": e.Cmd, "icon": e.Icon, "color": e.Color} {
			if v == "" {
				t.Errorf("%s: no %s", e.ID, field)
			}
		}
		if !state.ValidID(e.ID) || !regexp.MustCompile(`^#[0-9a-f]{6}$`).MatchString(e.Color) || !strings.HasPrefix(e.Homepage, "https://") {
			t.Errorf("%s: bad id, color or homepage", e.ID)
		}
		if !strings.Contains(string(ui), "\n  "+e.Icon+": '") {
			t.Errorf("%s: the UI has no icon named %s", e.ID, e.Icon)
		}
		app := e.App(e.ID)
		if (app.Kind == state.KindWeb) != (app.Web != "") {
			t.Errorf("%s: kind is %q but web is %q", e.ID, app.Kind, app.Web)
		}
		if err := gateway.Check(app); err != nil {
			t.Errorf("%s: %v", e.ID, err)
		}
		cmd := exec.Command("sh", "-n")
		cmd.Stdin = strings.NewReader(e.Script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: install.sh doesn't parse: %s", e.ID, out)
		}
		own, err := files.ReadFile("apps/" + e.ID + "/install.sh")
		if err != nil {
			t.Fatal(err)
		}
		// A download without checksums for both processors isn't pinned.
		if n := strings.Count(string(own), "fetch "); n > 0 && len(regexp.MustCompile(`\b[0-9a-f]{64}\b`).FindAll(own, -1)) != 2*n {
			t.Errorf("%s: downloads need one checksum each for arm64 and amd64", e.ID)
		}
	}
}

// Several apps that need Node can be installed at the same time. They share
// one copy, so they have to take turns getting it.
func TestSharedNode(t *testing.T) {
	dir := t.TempDir()
	// Stand-ins for the network and the archive, slow enough to overlap.
	bin := filepath.Join(dir, "bin")
	os.Mkdir(bin, 0o755)
	for name, script := range map[string]string{
		"curl":      `while [ $# -gt 1 ]; do [ "$1" = -o ] && echo archive >"$2"; shift; done; sleep .2; echo got >>"$PHONED_RUNTIME/downloads"`,
		"sha256sum": `cat >/dev/null`,
		"tar":       `while [ $# -gt 1 ]; do [ "$1" = -C ] && to=$2; shift; done; for d in bin lib share; do sleep .1; mkdir "$to/$d" || exit 1; done; printf '#!/bin/sh\n' >"$to/bin/node"; chmod +x "$to/bin/node"`,
		"node":      `exit 1`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	prelude, err := files.ReadFile("prelude.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(prelude) + "\nneed_node 20\nnode && echo node works\n"
	var wg sync.WaitGroup
	for _, id := range []string{"a", "b", "c"} {
		app := filepath.Join(dir, id)
		os.Mkdir(app, 0o755)
		wg.Go(func() {
			cmd := exec.Command("sh", "-c", script)
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "APP_DIR="+app, "PHONED_RUNTIME="+dir)
			if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "node works") {
				t.Errorf("%s: %v\n%s", id, err, out)
			}
			if env, _ := os.ReadFile(app + "/.env.sh"); !strings.Contains(string(env), "/node-v") {
				t.Errorf("%s doesn't know where Node is: %q", id, env)
			}
		})
	}
	wg.Wait()
	if got, _ := os.ReadFile(dir + "/downloads"); strings.Count(string(got), "got") != 1 {
		t.Errorf("downloaded %d times", strings.Count(string(got), "got"))
	}
	if left, _ := filepath.Glob(dir + "/*.part*"); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}
