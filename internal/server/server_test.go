package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gorilla/websocket"

	"phoned/internal/config"
	"phoned/internal/runner"
	"phoned/internal/state"
)

// The agent launches its own binary as the wrapper, which here is this test.
func TestMain(m *testing.M) {
	if len(os.Args) > 5 && os.Args[1] == "run" {
		os.Setenv("PHONED_DIR", os.Args[5])
		os.Exit(runner.Main(os.Args[3], len(os.Args) > 6))
	}
	os.Exit(m.Run())
}

type phoned struct {
	t   *testing.T
	s   *Server
	url string
}

// start runs a phoned with a state folder and a tmux server of its own.
func start(t *testing.T) *phoned {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("needs tmux")
	}
	dir, err := os.MkdirTemp("", "ph") // short: socket paths have a limit
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PHONED_DIR", dir+"/p")
	t.Setenv("TMUX_TMPDIR", dir)
	t.Setenv("TMUX", "")
	os.Unsetenv("TMUX")
	t.Setenv("HOME", dir)
	s, err := New(Options{Listen: "127.0.0.1:0", AppPorts: [2]int{20000, 60000}, Version: "test",
		Web: fstest.MapFS{"index.html": {Data: []byte(`<script src="js/a.js"></script>`)}, "js/a.js": {Data: []byte("let a = 1;")}}})
	if err != nil {
		t.Fatal(err)
	}
	go s.hub.run()
	srv := httptest.NewServer(s.routes())
	t.Cleanup(func() {
		srv.Close()
		exec.Command("tmux", "kill-server").Run()
		time.Sleep(200 * time.Millisecond)
		os.RemoveAll(dir)
	})
	return &phoned{t, s, srv.URL}
}

func (p *phoned) call(method, path string, in any, out any) int {
	p.t.Helper()
	b, _ := json.Marshal(in)
	req, _ := http.NewRequest(method, p.url+path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+p.s.token)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		p.t.Fatal(err)
	}
	defer r.Body.Close()
	if out != nil {
		json.NewDecoder(r.Body).Decode(out)
	}
	return r.StatusCode
}

type appInfo struct {
	ID, Status, Line string
	Restarts         int
	HasWindow        bool   `json:"has_window"`
	StartedAt        string `json:"started_at"`
}

func (p *phoned) app(id string) appInfo {
	var st struct{ Apps []appInfo }
	p.call("GET", "/api/status", nil, &st)
	for _, a := range st.Apps {
		if a.ID == id {
			return a
		}
	}
	return appInfo{}
}

func (p *phoned) wait(what string, ok func() bool) {
	p.t.Helper()
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(40 * time.Millisecond) {
		if ok() {
			return
		}
	}
	p.t.Fatalf("timed out: %s", what)
}

func (p *phoned) status(id, want string) {
	p.t.Helper()
	p.wait(id+" to be "+want+", is "+p.app(id).Status, func() bool { return p.app(id).Status == want })
}

type terminal struct {
	*websocket.Conn
	screen  strings.Builder
	history string
	synced  bool // the last request for history was answered
	ended   bool
}

func (p *phoned) terminal(where string) *terminal {
	p.t.Helper()
	c, _, err := websocket.DefaultDialer.Dial(strings.Replace(p.url, "http", "ws", 1)+"/api/term?cols=80&rows=24&token="+p.s.token+"&"+where, nil)
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { c.Close() })
	tm := &terminal{Conn: c}
	// Old versions of tmux drop what is typed before there's a screen.
	tm.until(func() bool { return tm.screen.Len() > 0 || tm.ended })
	return tm
}

// until reads until ok says so or a few seconds pass.
func (tm *terminal) until(ok func() bool) bool {
	for !ok() {
		tm.SetReadDeadline(time.Now().Add(6 * time.Second))
		kind, b, err := tm.ReadMessage()
		switch {
		case err != nil:
			return false
		case kind == websocket.TextMessage:
			tm.ended = tm.ended || strings.Contains(string(b), `"exit"`)
		case b[0] == frameHistory:
			tm.history, tm.synced = string(b[2:]), true
		default:
			tm.screen.Write(b[1:])
		}
	}
	return true
}
func (tm *terminal) shows(s string) bool {
	return tm.until(func() bool { return strings.Contains(tm.screen.String(), s) })
}
func (tm *terminal) keys(s string) { tm.WriteMessage(websocket.BinaryMessage, []byte(s)) }

func TestAppLifecycle(t *testing.T) {
	p := start(t)
	// sh stays the parent of sleep, like "cd x && node server.js": stopping
	// has to reach the child too.
	mark := fmt.Sprintf("86%d", os.Getpid())
	children := func() int {
		out, _ := exec.Command("pgrep", "-fc", "^sleep "+mark).Output()
		var n int
		fmt.Sscan(string(out), &n)
		return n
	}
	if c := p.call("POST", "/api/apps", map[string]any{"name": "My Bot", "cmd": "echo ready " + strings.Repeat("x", 150) + "; sleep " + mark + "; echo after", "autorestart": "on-crash"}, nil); c != 201 {
		t.Fatalf("create: %d", c)
	}
	p.status("my-bot", "running")
	// The line is longer than the window is wide, but shown from its start.
	p.wait("output", func() bool { return strings.HasPrefix(p.app("my-bot").Line, "ready x") })

	p.call("POST", "/api/apps/my-bot/action", map[string]string{"action": "stop"}, nil)
	p.status("my-bot", "stopped")
	p.wait("children to end", func() bool { return children() == 0 })
	if a := p.app("my-bot"); !a.HasWindow {
		t.Error("stopping closed the window with the output")
	}

	p.call("POST", "/api/apps/my-bot/action", map[string]string{"action": "start"}, nil)
	p.status("my-bot", "running")
	for range 6 { // more than the crash-loop limit: these aren't crashes
		before := p.app("my-bot").StartedAt
		p.call("POST", "/api/apps/my-bot/action", map[string]string{"action": "restart"}, nil)
		p.wait("restart", func() bool {
			a := p.app("my-bot")
			return a.StartedAt != before && a.Status == "running" && children() == 1
		})
	}
	if a := p.app("my-bot"); a.Restarts != 0 {
		t.Errorf("restarting by hand counted as %d automatic restarts", a.Restarts)
	}
	if c := p.call("GET", "/api/apps/my-bot/crash", nil, nil); c != 404 {
		t.Error("restarting by hand left a crash log")
	}

	// Ctrl-C in its terminal ends the app but not its window.
	tm := p.terminal("app=my-bot")
	tm.shows("ready")
	tm.keys("\x03")
	if !tm.shows("interrupted") {
		t.Errorf("after ctrl-c: %q", tm.screen.String())
	}
	p.status("my-bot", "stopped")

	p.call("DELETE", "/api/apps/my-bot", nil, nil)
	if !tm.until(func() bool { return tm.ended }) {
		t.Error("removing the app didn't end its terminal")
	}
	if left, _ := filepath.Glob(config.StateDir() + "/*"); len(left) > 0 {
		t.Errorf("removing the app left %v", left)
	}
}

// Children can outlive their parent, for example when Android kills only the
// parent to free memory. They'd keep the app's port, so its next start would
// fail, and nobody would know they're there.
func TestOrphans(t *testing.T) {
	p := start(t)
	mark := fmt.Sprintf("87%d", os.Getpid())
	orphans := func() int {
		out, _ := exec.Command("pgrep", "-fc", "^sleep "+mark).Output()
		var n int
		fmt.Sscan(string(out), &n)
		return n
	}
	killShell := func() {
		rs, err := state.ReadRunState("a")
		if err != nil || rs == nil {
			t.Fatal(rs, err)
		}
		syscall.Kill(rs.PID, syscall.SIGKILL)
		p.status("a", "crashed")
		if orphans() != 1 {
			t.Fatal("this test needs the child to survive its parent")
		}
	}
	p.call("POST", "/api/apps", map[string]any{"name": "a", "cmd": "sleep " + mark + "; true"}, nil)
	p.status("a", "running")
	p.wait("child", func() bool { return orphans() == 1 })
	first, _ := exec.Command("pgrep", "-f", "^sleep "+mark).Output()

	killShell()
	p.call("POST", "/api/apps/a/action", map[string]string{"action": "start"}, nil)
	p.status("a", "running")
	p.wait("the old child to be replaced", func() bool {
		now, _ := exec.Command("pgrep", "-f", "^sleep "+mark).Output()
		return orphans() == 1 && string(now) != string(first)
	})

	killShell()
	p.call("DELETE", "/api/apps/a", nil, nil)
	p.wait("everything to be gone after deleting", func() bool { return orphans() == 0 })
}

// The last button pressed wins, however quickly it follows the one before
// it, and nothing along the way looks like the app failed.
func TestQuickPresses(t *testing.T) {
	p := start(t)
	for name, cmd := range map[string]string{
		"quick": "exec sleep 999",
		"slow":  "trap 'sleep .15; exit 0' TERM; while :; do sleep .05; done", // finishes its work first
	} {
		p.call("POST", "/api/apps", map[string]any{"name": name, "cmd": cmd, "autorestart": "on-crash"}, nil)
	}
	var wg sync.WaitGroup
	for _, id := range []string{"quick", "slow"} {
		p.status(id, "running")
		wg.Go(func() {
			app := state.App{ID: id}
			for _, c := range []struct{ press, want string }{
				{"stop", "stopped"},
				{"start", "running"},
				{"restart stop", "stopped"},
				{"start stop", "stopped"},
				{"start restart", "running"},
				{"stop start", "running"},
				{"stop restart", "running"},
				{"restart stop start stop", "stopped"},
				{"restart restart", "running"},
			} {
				for _, action := range strings.Fields(c.press) {
					p.call("POST", "/api/apps/"+id+"/action", map[string]string{"action": action}, nil)
				}
				// Watch closely until it has been what it should be for a while.
				var since time.Time
				trail := []string{}
				for end := time.Now().Add(4 * time.Second); ; time.Sleep(200 * time.Microsecond) {
					st := state.Inspect(app).Status
					if len(trail) == 0 || trail[len(trail)-1] != st {
						trail = append(trail, st)
						since = time.Now()
					}
					if st == c.want && time.Since(since) > 450*time.Millisecond {
						break
					}
					if time.Now().After(end) {
						t.Errorf("%s: %s: ended up %s", id, c.press, st)
						break
					}
				}
				for _, st := range trail {
					if st != "running" && st != "stopped" {
						t.Errorf("%s: %s: looked %s on the way: %v", id, c.press, st, trail)
					}
				}
			}
		})
	}
	wg.Wait()
}

// TestCtrlC presses it in an app's terminal at the moments when the app isn't
// there to receive it.
func TestCtrlC(t *testing.T) {
	p := start(t)
	// The first run leaves something behind that won't go when asked, which
	// holds up the next start.
	mark, ran := fmt.Sprintf("87%d", os.Getpid()), config.Dir()+"/ran"
	p.call("POST", "/api/apps", map[string]any{"name": "app", "autorestart": "on-crash",
		"cmd": "[ -e " + ran + " ] || { touch " + ran + "; (trap '' TERM; exec sleep " + mark + ") & }; exit 1"}, nil)
	p.wait("window", func() bool { return p.app("app").HasWindow })
	tm := p.terminal("app=app")
	press := func(when, shown string) {
		t.Helper()
		seen := func(s string) int { return strings.Count(tm.screen.String(), s) }
		stops := seen("stopped")
		if !tm.until(func() bool { return seen(shown) > 0 }) {
			t.Fatalf("never saw %q", shown)
		}
		tm.keys("\x03")
		if !tm.until(func() bool { return seen("stopped") > stops }) {
			t.Fatalf("%s, ctrl-c did nothing: %q", when, tm.screen.String())
		}
		p.status("app", "stopped")
	}
	press("while waiting to restart", "restarting in")
	tm.screen.Reset()
	go p.call("POST", "/api/apps/app/action", map[string]string{"action": "start"}, nil)
	press("while starting", "$ [ -e")
	if out, _ := exec.Command("pgrep", "-f", "^sleep "+mark).Output(); len(out) > 0 {
		t.Errorf("left behind: %s", out)
	}
}

func TestCrash(t *testing.T) {
	p := start(t)
	p.call("POST", "/api/apps", map[string]any{"name": "boom", "cmd": "echo last words; exit 3"}, nil)
	p.status("boom", "crashed")
	req, _ := http.NewRequest("GET", p.url+"/api/apps/boom/crash", nil)
	req.Header.Set("Authorization", "Bearer "+p.s.token)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(r.Body); !strings.Contains(string(b), "last words") {
		t.Errorf("crash log: %q", b)
	}
	// A terminal app that ends normally closes, like any app.
	p.call("POST", "/api/apps", map[string]any{"name": "quick", "cmd": "sleep .2", "kind": "terminal"}, nil)
	p.status("quick", "exited")
	p.wait("window to close", func() bool { return !p.app("quick").HasWindow })
}

// A reboot takes tmux and everything in it down at once. That's not a crash,
// and one request brings back what was running, and only that.
func TestReboot(t *testing.T) {
	p := start(t)
	for _, n := range []string{"one", "two", "off"} {
		p.call("POST", "/api/apps", map[string]any{"name": n, "cmd": "sleep 300"}, nil)
		p.status(n, "running")
	}
	p.call("POST", "/api/apps/off/action", map[string]string{"action": "stop"}, nil)
	p.status("off", "stopped")
	exec.Command("tmux", "kill-server").Run()
	p.status("one", "killed")
	p.status("two", "killed")
	p.status("off", "stopped")
	var r struct{ Restarted []string }
	p.call("POST", "/api/restart-killed", nil, &r)
	if got := strings.Join(r.Restarted, " "); got != "one two" {
		t.Errorf("restarted %q", got)
	}
	p.status("one", "running")
	p.status("two", "running")
}

func TestTerminal(t *testing.T) {
	p := start(t)
	var win struct{ ID string }
	p.call("POST", "/api/windows", nil, &win)
	tm := p.terminal("window=" + win.ID)
	tm.keys("PS1='>'; echo $((40+2))-héllo\r")
	if !tm.shows("42-héllo") {
		t.Fatalf("screen: %q", tm.screen.String())
	}
	// tmux skips most of a burst, but the scrollback has to have it all.
	tm.keys("seq 1 1000\r")
	tm.shows("1000")
	p.wait("scrollback", func() bool {
		tm.synced = false // the answer may be empty, while seq hasn't started
		tm.WriteJSON(termMsg{T: "history"})
		return tm.until(func() bool { return tm.synced }) && strings.Contains(tm.history, "\r\n977")
	})
	for _, n := range []string{"\r\n1\r\n2\r\n", "\r\n500\r\n501\r\n"} {
		if !strings.Contains(tm.history, n) {
			t.Errorf("scrollback has a hole at %q", n)
		}
	}
	// Two viewers share a window, and leaving doesn't leave anything behind.
	other := p.terminal("window=" + win.ID)
	other.keys("echo sha''red\r")
	if !tm.shows("shared") {
		t.Error("second viewer's typing isn't visible in the first")
	}
	// The window has one size: that of the viewer used last. Coming back to
	// a viewer counts, even before anything is typed.
	size := func(want string) {
		t.Helper()
		var got string
		p.wait("window size "+want, func() bool {
			out, _ := exec.Command("tmux", "display-message", "-p", "-t", win.ID, "#{window_width}x#{window_height}").Output()
			got = strings.TrimSpace(string(out))
			return got == want
		})
	}
	tm.WriteJSON(termMsg{T: "resize", Cols: 45, Rows: 20})
	size("45x20")
	other.WriteJSON(termMsg{T: "resize", Cols: 120, Rows: 40})
	size("120x40")
	tm.WriteJSON(termMsg{T: "resize", Cols: 45, Rows: 20})
	size("45x20")
	tm.Close()
	other.Close()
	p.wait("views to be cleaned up", func() bool {
		out, _ := exec.Command("tmux", "list-sessions").Output()
		return !strings.Contains(string(out), "phoned-view")
	})
	last := p.terminal("window=" + win.ID)
	last.keys("exit\r")
	if !last.until(func() bool { return last.ended }) {
		t.Error("closing the shell didn't end the terminal")
	}
	if c := p.call("GET", "/api/term?window=@0;kill-server", nil, nil); c != 400 {
		t.Errorf("made-up window id: %d", c)
	}
}

func TestOpenWebApp(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("needs python3")
	}
	p := start(t)
	port := 20000 + os.Getpid()%20000
	p.call("POST", "/api/apps", map[string]any{"name": "site", "kind": "web", "web": fmt.Sprint(port), "start": false,
		"cmd": "echo it works > index.html; exec python3 -m http.server $PORT --bind 127.0.0.1"}, nil)
	// Opening starts it and waits until there is something to see.
	var o struct {
		Ready  bool
		Port   int
		Ticket string
	}
	p.call("POST", "/api/apps/site/open", nil, &o)
	if !o.Ready {
		t.Fatalf("not ready: %+v, app %+v", o, p.app("site"))
	}
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	r, err := c.Get(fmt.Sprintf("http://127.0.0.1:%d/__phoned/enter?k=%s&to=/", o.Port, o.Ticket))
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(r.Body); string(b) != "it works\n" {
		t.Errorf("page: %d %q", r.StatusCode, b)
	}
	// One that ends early is reported quickly instead of after a timeout.
	p.call("POST", "/api/apps", map[string]any{"name": "broken", "kind": "web", "web": "1", "cmd": "exit 1", "start": false}, nil)
	began := time.Now()
	p.call("POST", "/api/apps/broken/open", nil, &o)
	if o.Ready || time.Since(began) > 6*time.Second {
		t.Errorf("broken app: ready=%v after %s", o.Ready, time.Since(began))
	}
}

func TestAuthAndValidation(t *testing.T) {
	p := start(t)
	for _, path := range []string{"/api/status", "/api/settings", "/api/store", "/api/events", "/api/term?window=@1", "/api/status?token=" + p.s.token} {
		r, err := http.Get(p.url + path)
		if err != nil {
			t.Fatal(err)
		}
		if r.StatusCode != 401 {
			t.Errorf("%s without a token: %d", path, r.StatusCode)
		}
	}
	for _, bad := range []map[string]any{
		{"name": "", "cmd": "x"}, {"name": "x"}, {"name": "x", "cmd": "x", "autorestart": "maybe"}, {"name": "x", "cmd": "x", "kind": "web"},
		{"name": "x", "cmd": "x", "web": "nope"}, {"name": "x", "cmd": "x", "schedule": "often"}, {"name": "x", "cmd": "x", "color": "red;"},
		{"name": "x", "cmd": "x", "env": map[string]string{"A B": "1"}},
	} {
		if c := p.call("POST", "/api/apps", bad, nil); c != 400 {
			t.Errorf("%v: %d", bad, c)
		}
	}
	// Files are named by content, so browsers can keep them forever.
	r, _ := http.Get(p.url + "/")
	page, _ := io.ReadAll(r.Body)
	src := strings.Split(string(page), `"`)[1]
	if !strings.HasPrefix(src, "js/a.js?v=") || !strings.Contains(r.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Errorf("page: %s %v", page, r.Header)
	}
	if r, _ := http.Get(p.url + "/" + src); !strings.Contains(r.Header.Get("Cache-Control"), "immutable") {
		t.Errorf("script caching: %v", r.Header)
	}
}

// New apps go to the end of the home screen, whatever they're called.
func TestHomeOrder(t *testing.T) {
	p := start(t)
	for _, n := range []string{"zebra", "mango", "apple"} {
		p.call("POST", "/api/apps", map[string]any{"name": n, "cmd": "true", "start": false}, nil)
	}
	var st struct{ Home []string }
	p.call("GET", "/api/settings", nil, &st)
	if got := strings.Join(st.Home, " "); got != "zebra mango apple" {
		t.Errorf("order: %s", got)
	}
}

func TestWelcome(t *testing.T) {
	p := start(t)
	say := func(ip string) string {
		var b strings.Builder
		p.s.welcome(&b, &net.TCPAddr{IP: net.ParseIP(ip), Port: 8689})
		return b.String()
	}
	link := "/#t=" + p.s.token
	if s := say("127.0.0.1"); !strings.Contains(s, "http://127.0.0.1:8689"+link) || !strings.Contains(s, "--listen 0.0.0.0:8689") {
		t.Error("only this machine:\n" + s)
	}
	if s := say("100.64.1.2"); !strings.Contains(s, "http://100.64.1.2:8689"+link) || !strings.Contains(s, "█") {
		t.Error("one address, with a code to scan:\n" + s)
	}
	for _, o := range reachable() {
		if s := say("0.0.0.0"); !strings.Contains(s, "http://"+o.ip.String()+":8689"+link) || !strings.Contains(s, "http://127.0.0.1:8689"+link) {
			t.Error("all addresses:\n" + s)
		}
	}
	// A second copy on the same address says what's wrong.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	p.s.opt.Listen = ln.Addr().String()
	if err := p.s.ListenAndServe(); err == nil || !strings.Contains(err.Error(), "another phoned") {
		t.Error(err)
	}
}
