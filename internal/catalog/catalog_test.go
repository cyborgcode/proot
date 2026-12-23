package catalog

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"phoned/internal/config"
	"phoned/internal/state"
)

// Every app in the store has to be complete: people see all of this.
func TestEntries(t *testing.T) {
	t.Setenv("PHONED_DIR", t.TempDir()) // without anyone's own apps
	ui, err := os.ReadFile("../../web/js/core.js")
	if err != nil {
		t.Fatal(err)
	}
	if len(All()) == 0 {
		t.Fatal("the store is empty")
	}
	for _, e := range All() {
		if err := e.check(); err != nil {
			t.Errorf("%s: %v", e.ID, err)
		}
		for field, v := range map[string]string{"name": e.Name, "version": e.Version, "category": e.Category, "tagline": e.Tagline,
			"about": e.About, "size": e.Size, "homepage": e.Homepage, "cmd": e.Cmd, "icon": e.Icon, "color": e.Color} {
			if v == "" {
				t.Errorf("%s: no %s", e.ID, field)
			}
		}
		if !strings.HasPrefix(e.Homepage, "https://") {
			t.Errorf("%s: homepage has to start with https://", e.ID)
		}
		if !strings.Contains(string(ui), "\n  "+e.Icon+": '") {
			t.Errorf("%s: the UI has no icon named %s", e.ID, e.Icon)
		}
		app := e.App(e.ID)
		if (app.Kind == state.KindWeb) != (app.Web != "") {
			t.Errorf("%s: kind is %q but web is %q", e.ID, app.Kind, app.Web)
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
		// A download that depends on the processor needs a checksum for both.
		count := func(what string) int { return len(regexp.MustCompile(what).FindAll(own, -1)) }
		sums, both := count(`\b[0-9a-f]{64}\b`), count(`by_arch [0-9a-f]{64}\b`)
		if n := count(`(?m)^\s*(.*\|\| )?(fetch "(http|\$models)|model [a-z])`); sums != n+both || strings.Contains(string(own), "$ARCH") && both == 0 {
			t.Errorf("%s: %d downloads with %d checksums, of which %d are for both processors", e.ID, n, sums, both)
		}
	}
}

// People's own apps say what's wrong with them, and never break the store.
func TestOwn(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PHONED_DIR", dir)
	good := `"name": "A", "kind": "service", "cmd": "true"`
	for name, files := range map[string][3]string{ // app.json, install.sh, what's wrong with it
		"good":      {"{" + good + "}", "say hi", ""},
		"bare":      {"{" + good + "}", "", ""}, // nothing to install
		"memos":     {`{"name": "My Memos", "kind": "service", "cmd": "true"}`, "", ""},
		"comma":     {"{\n" + good + ",\n}", "", "app.json, line 3: invalid character '}'"},
		"cut":       {"{" + good, "", "isn't complete"},
		"empty":     {"", "", "isn't complete"},
		"number":    {"{" + good + ",\n\"version\": 2}", "", `app.json, line 2: "version" can't be a number`},
		"typo":      {"{" + good + `, "restart": "always"}`, "", `app.json: unknown field "restart"`},
		"nothing":   {"{}", "", "needs a name and a command"},
		"pageless":  {`{"name": "A", "kind": "web", "cmd": "true"}`, "", "needs the port"},
		"badport":   {`{"name": "A", "kind": "web", "web": "home", "cmd": "true"}`, "", "not a port"},
		"Big Name":  {"{" + good + "}", "", "small letters"},
		".git":      {"{" + good + "}", "", "-"},
		"no-app":    {"", "echo", "-"}, // see below
		"notes.txt": {},
	} {
		if name == "notes.txt" {
			os.WriteFile(filepath.Join(dir, "store", name), nil, 0o644)
			continue
		}
		os.MkdirAll(filepath.Join(dir, "store", name), 0o755)
		if name != "no-app" {
			os.WriteFile(filepath.Join(dir, "store", name, "app.json"), []byte(files[0]), 0o644)
		}
		if files[1] != "" {
			os.WriteFile(filepath.Join(dir, "store", name, "install.sh"), []byte(files[1]), 0o644)
		}
		i := index(All(), name)
		switch {
		case files[2] == "-":
			if i >= 0 {
				t.Errorf("%s shouldn't be listed", name)
			}
			continue
		case i < 0:
			t.Errorf("%s isn't listed", name)
			continue
		}
		e := All()[i]
		if e.Folder == "" || (e.Problem == "") != (files[2] == "") || !strings.Contains(e.Problem, files[2]) {
			t.Errorf("%s: problem is %q, not %q (folder %q)", name, e.Problem, files[2], e.Folder)
		}
		if got, ok := Get(name); ok != state.ValidID(name) || ok && got.Problem != e.Problem {
			t.Errorf("%s: Get finds something else: %+v", name, got)
		}
	}
	memos := slices.DeleteFunc(All(), func(e Entry) bool { return e.ID != "memos" })
	if e, _ := Get("memos"); e.Name != "My Memos" || len(memos) != 1 || memos[0].Name != "My Memos" {
		t.Errorf("one's own Memos should take the place of the built-in one: %+v", memos)
	}
	if e, ok := Get("files"); !ok || e.Folder != "" {
		t.Errorf("built-in apps are still there: %+v", e)
	}
	if e, ok := Get("../store/good"); ok {
		t.Errorf("an id is not a path: %+v", e)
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

// TestPath: inside proot-distro PATH ends with programs made for Android.
func TestPath(t *testing.T) {
	dir := t.TempDir()
	termux := filepath.Join(dir, "com.termux/files/usr/bin")
	os.MkdirAll(termux, 0o755)
	os.WriteFile(filepath.Join(termux, "node"), []byte("#!/bin/sh\necho 99.0.0\n"), 0o755)
	os.WriteFile(filepath.Join(termux, "only-in-termux"), []byte("#!/bin/sh\n"), 0o755)
	prelude, err := files.ReadFile("prelude.sh")
	if err != nil {
		t.Fatal(err)
	}
	run := func(path string) string {
		cmd := exec.Command("/bin/sh", "-c", string(prelude)+"\ncommand -v only-in-termux || :\necho \"PATH=$PATH\"")
		cmd.Env = []string{"PATH=" + path, "APP_DIR=" + dir}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if got := run("/usr/local/bin:/usr/bin:/bin:/system/bin:" + termux); got != "PATH=/usr/local/bin:/usr/bin:/bin" {
		t.Errorf("in proot-distro: %s", got)
	}
	if got := run("/usr/bin:/bin"); got != "PATH=/usr/bin:/bin" {
		t.Errorf("elsewhere: %s", got)
	}
}

// Beeper's own tool chooses the port, and leaves its server running in the
// background. The app has to use that port, and take over from that server.
func TestBeeperStart(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("needs Node.js")
	}
	install, err := files.ReadFile("apps/beeper/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, script, _ := strings.Cut(string(install), "<<'START'\n")
	script, _, found := strings.Cut(script, "\nSTART\n")
	if !found {
		t.Fatal("install.sh doesn't write start.sh anymore")
	}
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	for name, text := range map[string]string{
		"targets/server.json": `{"port": 4567, "dataDir": "` + data + `"}`,
		"bin/beeper-server":   "#!/bin/sh\necho \"$@\"\nexec sleep 60\n",
	} {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// start runs start.sh until the server that it turns into says how it was started.
	start := func(args ...string) (*exec.Cmd, string) {
		cmd := exec.CommandContext(t.Context(), "sh", append([]string{"-c", script, "start.sh"}, args...)...)
		cmd.Env = append(os.Environ(), "BEEPER_CLI_CONFIG_DIR="+dir)
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		last := ""
		for lines := bufio.NewScanner(out); !strings.HasPrefix(last, "--") && lines.Scan(); {
			last = lines.Text()
		}
		return cmd, last
	}
	first, got := start()
	if want := "--host=127.0.0.1 --port=4567 --data-dir=" + data + " --server-env=production"; got != want {
		t.Fatalf("started with %q, not %q", got, want)
	}
	second, _ := start()
	if err := first.Wait(); err == nil || err.Error() != "signal: terminated" {
		t.Errorf("the server that was there: %v", err)
	}
	if stop, _ := start("stop"); stop.Wait() != nil {
		t.Error("stopping it failed")
	}
	if err := second.Wait(); err == nil || err.Error() != "signal: terminated" {
		t.Errorf("the second server: %v", err)
	}
}

// An app can bring files of its own. An update replaces them, and leaves alone
// what the app made.
func TestCopyFiles(t *testing.T) {
	t.Setenv("PHONED_DIR", t.TempDir())
	from, to := filepath.Join(config.StoreDir(), "mine"), t.TempDir()
	write := func(path, text string) {
		os.MkdirAll(filepath.Dir(path), 0o700)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, text := range map[string]string{"app.json": `{"cmd": "true"}`, "install.sh": "", "server.py": "new", ".hidden": "", "folder/x": ""} {
		write(filepath.Join(from, name), text)
	}
	write(filepath.Join(to, "server.py"), "old")
	write(filepath.Join(to, "account.json"), "keep")
	e, _ := Get("mine")
	if err := e.CopyFiles(to); err != nil {
		t.Fatal(err)
	}
	var got []string
	list, _ := os.ReadDir(to)
	for _, f := range list {
		b, _ := os.ReadFile(filepath.Join(to, f.Name()))
		got = append(got, f.Name()+"="+string(b))
	}
	if s := strings.Join(got, " "); s != "account.json=keep server.py=new" {
		t.Errorf("copied: %s", s)
	}
	if e, ok := Get("ringback"); !ok || e.CopyFiles(to) != nil {
		t.Error("a built-in app's files")
	}
	if _, err := os.Stat(filepath.Join(to, "compile.sh")); err != nil {
		t.Error(err)
	}
}
