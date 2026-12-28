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

	"github.com/creack/pty"
	"github.com/gorilla/websocket"

	"phoned/internal/config"
	"phoned/internal/runner"
	"phoned/internal/state"
	"phoned/internal/tmuxctl"
)

// The agent launches its own binary as the wrapper, which here is this test.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "run" {
		os.Exit(runner.Main(os.Args[2:]))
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
		Web: fstest.MapFS{"index.html": {Data: []byte(`<script src="js/a.js"></script><meta content="__PAGE__">`)}, "sw.js": {Data: []byte(`V = "__PAGE__", F = ["__FILES__"]`)}, "js/a.js": {Data: []byte("let a = 1;")}}})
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
	Name, Cmd        string
	Update           bool
	NextRun          *time.Time `json:"next_run"`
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
	tm := p.dial(where)
	// Old versions of tmux drop what is typed before there's a screen.
	tm.until(func() bool { return tm.screen.Len() > 0 || tm.ended })
	return tm
}

func (p *phoned) dial(where string) *terminal {
	p.t.Helper()
	if !strings.Contains(where, "cols=") {
		where += "&cols=80&rows=24"
	}
	c, _, err := websocket.DefaultDialer.Dial(strings.Replace(p.url, "http", "ws", 1)+"/api/term?token="+p.s.token+"&"+where, nil)
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { c.Close() })
	return &terminal{Conn: c}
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

// After a restart, the apps chosen for it start by themselves, even if they
// weren't running. Restarting only phoned leaves everything as it is.
func TestBoot(t *testing.T) {
	p := start(t)
	for _, n := range []string{"chosen", "chosen-off", "other"} {
		p.call("POST", "/api/apps", map[string]any{"name": n, "cmd": "sleep 300"}, nil)
		p.status(n, "running")
	}
	for _, n := range []string{"chosen", "chosen-off"} {
		var a state.App
		if p.call("PATCH", "/api/apps/"+n, map[string]any{"boot": true}, &a); !a.Boot || a.Cmd != "sleep 300" {
			t.Errorf("%s: %+v", n, a)
		}
	}
	p.call("POST", "/api/apps/chosen-off/action", map[string]string{"action": "stop"}, nil)
	p.status("chosen-off", "stopped")
	if ids, err := p.s.sup.Boot(); err != nil || len(ids) > 0 {
		t.Errorf("only phoned restarted: %v %v", ids, err)
	}
	p.status("chosen-off", "stopped")

	exec.Command("tmux", "kill-server").Run()
	p.status("chosen", "killed")
	if ids, err := p.s.sup.Boot(); err != nil || strings.Join(ids, " ") != "chosen chosen-off" {
		t.Errorf("after a restart: %v %v", ids, err)
	}
	p.status("chosen", "running")
	p.status("chosen-off", "running")
	p.status("other", "killed")

	p.call("PATCH", "/api/apps/chosen", map[string]any{"boot": false}, nil)
	p.call("PATCH", "/api/apps/chosen-off", map[string]any{"boot": false}, nil)
	exec.Command("tmux", "kill-server").Run()
	p.status("chosen", "killed")
	if ids, err := p.s.sup.Boot(); err != nil || len(ids) > 0 {
		t.Errorf("nothing chosen: %v %v", ids, err)
	}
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

// TestShortVisits: a viewer may be gone again before tmux has let it in.
func TestShortVisits(t *testing.T) {
	p := start(t)
	var win struct{ ID string }
	p.call("POST", "/api/windows", nil, &win)
	var all sync.WaitGroup
	var staying []*terminal
	for i := range 40 {
		if i%5 == 0 {
			staying = append(staying, p.dial("window="+win.ID))
		}
		tm := p.dial("window=" + win.ID)
		all.Add(1)
		go func() {
			defer all.Done()
			time.Sleep(time.Duration(i) * time.Millisecond)
			tm.Close()
		}()
	}
	all.Wait()
	// Those who come while others leave aren't thrown out with them.
	for i, tm := range staying {
		if !tm.until(func() bool { return tm.screen.Len() > 0 }) || tm.ended {
			t.Errorf("viewer %d never saw anything", i)
		}
		tm.Close()
	}
	sessions := func() string {
		out, _ := exec.Command("tmux", "list-sessions", "-F", "#{session_name}").Output()
		return string(out)
	}
	for end := time.Now().Add(5 * time.Second); strings.Contains(sessions(), tmuxctl.ViewPrefix); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d sessions left behind", strings.Count(sessions(), tmuxctl.ViewPrefix))
		}
	}
	if tm := p.terminal("window=" + win.ID); !tm.until(func() bool { return tm.screen.Len() > 0 }) {
		t.Error("the window doesn't open any more")
	}
}

// TestNarrowScreen: the first thing an app prints has to be in view on a
// phone, even if longer lines follow.
func TestNarrowScreen(t *testing.T) {
	p := start(t)
	page, _, err := websocket.DefaultDialer.Dial(strings.Replace(p.url, "http", "ws", 1)+"/api/events?cols=48&token="+p.s.token, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer page.Close()
	if _, _, err := page.ReadMessage(); err != nil {
		t.Fatal(err)
	}
	var app struct{ ID string }
	p.call("POST", "/api/apps", map[string]any{"name": "Banner", "cmd": "echo CODE 1234; echo " + strings.Repeat("and more ", 12) + "; sleep 60"}, &app)
	p.status(app.ID, "running")
	screen := func() string {
		out, _ := exec.Command("tmux", "capture-pane", "-p", "-t", app.ID).Output()
		return string(out)
	}
	width := func(want string) {
		t.Helper()
		p.wait("the window to be "+want+" wide", func() bool {
			out, _ := exec.Command("tmux", "display-message", "-p", "-t", app.ID, "#{window_width}").Output()
			return strings.TrimSpace(string(out)) == want
		})
	}
	p.wait("its output", func() bool { return strings.Contains(screen(), "and more") })
	p.terminal("app=" + app.ID + "&cols=48&rows=30")
	width("48")
	if s := screen(); !strings.HasPrefix(s, "$ echo CODE 1234") {
		t.Errorf("the first line is out of sight: %q", s)
	}
	// Its size isn't pinned: it follows whoever looks at it.
	p.terminal("app=" + app.ID + "&cols=120&rows=40")
	width("120")
}

// TestLastWindow: closing the last window ends the tmux server, and a new one
// may be wanted in just that moment.
func TestLastWindow(t *testing.T) {
	start(t)
	for i := range 40 {
		id, err := tmuxctl.NewWindow(config.SessionName, "", "/", nil)
		if err != nil {
			t.Fatalf("window %d: %v", i, err)
		}
		if err := tmuxctl.KillWindow(id); err != nil {
			t.Fatalf("closing window %d: %v", i, err)
		}
	}
}

// TestHungClient: tmux normally quits with its last window, but it waits for
// its clients. When one of them hangs, it goes on without any session.
func TestHungClient(t *testing.T) {
	p := start(t)
	id, err := tmuxctl.NewWindow(config.SessionName, "", "/", nil)
	if err != nil {
		t.Fatal(err)
	}
	client := exec.Command("tmux", "attach", "-t", "="+config.SessionName)
	client.Env = append(os.Environ(), "TERM=xterm")
	tty, err := pty.Start(client)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Process.Kill(); client.Wait(); tty.Close() })
	p.wait("a client", func() bool {
		out, _ := exec.Command("tmux", "list-clients").Output()
		return len(out) > 0
	})
	client.Process.Signal(syscall.SIGSTOP)
	if err := tmuxctl.KillWindow(id); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond) // it would be gone by now
	if out, err := exec.Command("tmux", "show-options", "-g", "status").CombinedOutput(); err != nil {
		t.Fatalf("tmux has quit, so this tests nothing: %s", out)
	}

	if wins, err := tmuxctl.ListWindows(); err != nil || len(wins) != 0 {
		t.Errorf("windows of a tmux without sessions: %v, %v", wins, err)
	}
	var made struct{ ID, Error string }
	if c := p.call("POST", "/api/windows", nil, &made); c != 201 {
		t.Fatalf("new terminal: %d %s", c, made.Error)
	}
	p.call("POST", "/api/apps", map[string]any{"name": "After", "cmd": "sleep 60"}, nil)
	p.status("after", "running")
}

// TestAdopt turns a terminal into an app that runs in the same folder.
func TestAdopt(t *testing.T) {
	p := start(t)
	var win struct{ ID, Path string }
	p.call("POST", "/api/windows", nil, &win)
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	tm := p.terminal("window=" + win.ID)
	tm.keys("cd '" + dir + "' && echo ar''rived\r")
	if !tm.shows("arrived") {
		t.Fatalf("screen: %q", tm.screen.String())
	}
	url := "/api/windows/" + strings.ReplaceAll(win.ID, "@", "%40")
	if p.call("GET", url, nil, &win); win.Path != dir {
		t.Errorf("the terminal is in %s, but it says %s", dir, win.Path)
	}
	var app struct{ ID, Error string }
	if c := p.call("POST", url+"/adopt", map[string]any{"name": "Taken over", "cwd": win.Path, "cmd": "pwd; sleep 60", "takeover": true}, &app); c != 201 {
		t.Fatalf("adopt: %d %s", c, app.Error)
	}
	p.status(app.ID, "running")
	if !p.terminal("app=" + app.ID).shows(dir) {
		t.Error("the app doesn't run in the terminal's folder")
	}
	p.wait("the old terminal to close", func() bool { return p.call("GET", url, nil, nil) == 404 })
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

// People can make their own store apps, and work on them while phoned runs.
func TestOwnStoreApp(t *testing.T) {
	p := start(t)
	folder := config.StoreDir() + "/hello"
	write := func(name, text string) {
		t.Helper()
		os.MkdirAll(folder, 0o755)
		if err := os.WriteFile(folder+"/"+name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	entry := func() (e struct{ ID, Name, Folder, Problem string }) {
		var st struct {
			Apps []struct{ ID, Name, Folder, Problem string }
		}
		p.call("GET", "/api/store", nil, &st)
		for _, a := range st.Apps {
			if a.ID == "hello" {
				return a
			}
		}
		return e
	}
	install := func() string {
		var r struct{ Error string }
		p.call("POST", "/api/store/hello/install", nil, &r)
		return r.Error
	}
	if e := entry(); e.ID != "" || !strings.Contains(install(), "not in the store") {
		t.Errorf("before there is one: %+v", e)
	}
	write("app.json", `{"name": "Hello", "kind": "service", "cmd": "cat $APP_DIR/words; sleep 60"`)
	if e := entry(); !strings.Contains(e.Problem, "isn't complete") || e.Folder != folder || !strings.Contains(install(), "isn't complete") {
		t.Errorf("with a mistake: %+v", e)
	}

	write("app.json", `{"name": "Hello", "version": "1", "kind": "service", "cmd": "cat $APP_DIR/words; sleep 60"}`)
	write("install.sh", "say Hi\necho first words >words")
	if e := entry(); e.Problem != "" || e.Name != "Hello" {
		t.Errorf("repaired: %+v", e)
	}
	if err := install(); err != "" {
		t.Fatal(err)
	}
	p.status("hello", "created")
	p.call("POST", "/api/apps/hello/action", map[string]string{"action": "start"}, nil)
	p.wait("its output", func() bool { return p.app("hello").Line == "first words" })
	// What someone chooses for themselves stays when there is a new version.
	p.call("PATCH", "/api/apps/hello", map[string]string{"name": "My hello"}, nil)

	write("install.sh", "echo second words >words")
	// $PHONED is this very program, for apps that are part of it.
	write("app.json", `{"name": "Hello again", "version": "2", "kind": "service", "cmd": "[ $PHONED -ef /proc/$PPID/exe ] && sed s/second/new/ $APP_DIR/words; sleep 60"}`)
	p.wait("an update", func() bool { return p.app("hello").Update })
	if err := install(); err != "" {
		t.Fatal(err)
	}
	p.status("hello", "created")
	if a := p.app("hello"); a.Name != "My hello" || !strings.Contains(a.Cmd, "sed ") || a.Update {
		t.Errorf("updated: %+v", a)
	}
	p.call("POST", "/api/apps/hello/action", map[string]string{"action": "start"}, nil)
	p.wait("its new output", func() bool { return p.app("hello").Line == "new words" })

	p.call("DELETE", "/api/apps/hello", nil, nil)
	if _, err := os.Stat(config.AppDir("hello")); err == nil || entry().Problem != "" || entry().ID == "" {
		t.Errorf("removing it should delete what was installed, and only that")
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
		{"name": "x", "cmd": "x", "web": "nope"}, {"name": "x", "cmd": "x", "schedule": "often"}, {"name": "x", "cmd": "x", "schedule": "TZ=UTC"}, {"name": "x", "cmd": "x", "color": "red;"},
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
	// Installed apps store exactly the files that the page names, and know which page that is.
	r, _ = http.Get(p.url + "/sw.js")
	if sw, _ := io.ReadAll(r.Body); string(sw) != `V = "`+p.s.assets.page+`", F = ["`+src+`"]` || !strings.Contains(string(page), p.s.assets.page) || r.Header.Get("Cache-Control") != "no-cache" {
		t.Errorf("sw.js: %s %v", sw, r.Header)
	}
	if r, _ := http.Get(p.url + "/" + src); !strings.Contains(r.Header.Get("Cache-Control"), "immutable") {
		t.Errorf("script caching: %v", r.Header)
	}
}

// New apps go to the end of the home screen, whatever they're called.
// TestAskAgain: the Terminal app opens a shell when it hears that there is
// none, so it has to be told each time, even if nothing changed.
func TestAskAgain(t *testing.T) {
	p := start(t)
	ws, _, err := websocket.DefaultDialer.Dial(strings.Replace(p.url, "http", "ws", 1)+"/api/events?token="+p.s.token, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	for i := range 3 {
		ws.WriteJSON(map[string]any{"t": "want", "windows": true})
		asked := time.Now()
		for m := struct{ T string }{}; m.T != "windows"; {
			ws.SetReadDeadline(asked.Add(5 * time.Second))
			if err := ws.ReadJSON(&m); err != nil {
				t.Fatalf("asked for the windows, time %d: %v", i+1, err)
			}
		}
		if took := time.Since(asked); took > 200*time.Millisecond {
			t.Errorf("time %d: the answer took %v", i+1, took)
		}
		ws.WriteJSON(map[string]any{"t": "want"})
		time.Sleep(600 * time.Millisecond)
	}
}

// TestPageVersion: the page reloads itself when this isn't its version.
func TestPageVersion(t *testing.T) {
	p := start(t)
	ws, _, err := websocket.DefaultDialer.Dial(strings.Replace(p.url, "http", "ws", 1)+"/api/events?token="+p.s.token, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	var state struct{ T, Page string }
	for state.T != "state" {
		if err := ws.ReadJSON(&state); err != nil {
			t.Fatal(err)
		}
	}
	r, err := http.Get(p.url)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	if page, _ := io.ReadAll(r.Body); state.Page == "" || !strings.Contains(string(page), `content="`+state.Page+`"`) {
		t.Errorf("the server says its page is %q, but serves %s", state.Page, page)
	}
}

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

// A schedule means the time where it was written, wherever the server is.
func TestScheduleZone(t *testing.T) {
	p := start(t)
	for zone, want := range map[string]string{"Asia/Tokyo": "18:00", "America/Phoenix": "10:00"} {
		var app state.App
		id := strings.ToLower(filepath.Base(zone))
		p.call("POST", "/api/apps", map[string]any{"name": id, "cmd": "true", "start": false, "schedule": "0 3 * * *", "zone": zone}, &app)
		if got := p.app(id).NextRun; app.Zone != zone || got == nil || got.UTC().Format("15:04") != want {
			t.Errorf("3:00 in %s is %v, not %s in UTC (saved as %q)", zone, got, want, app.Zone)
		}
		// Changing something else leaves it alone, clearing it doesn't.
		if p.call("PATCH", "/api/apps/"+id, map[string]string{"color": "#112233"}, &app); app.Zone != zone {
			t.Errorf("zone is now %q", app.Zone)
		}
		app = state.App{}
		if p.call("PATCH", "/api/apps/"+id, map[string]string{"schedule": ""}, &app); app.Zone != "" {
			t.Errorf("no schedule, but still in %q", app.Zone)
		}
	}
	var app state.App
	p.call("POST", "/api/apps", map[string]any{"name": "odd", "cmd": "true", "start": false, "schedule": "0 3 * * *", "zone": "Etc/Unknown"}, &app)
	if app.Zone != "" || p.app("odd").NextRun == nil {
		t.Errorf("a browser that doesn't know its zone: %+v", app)
	}
}

func TestName(t *testing.T) {
	p := start(t)
	var st state.Settings
	if p.call("PATCH", "/api/settings", map[string]string{"name": " My  old\nphone "}, &st); hostName(st) != "My old phone" {
		t.Errorf("called %q", hostName(st))
	}
	if p.call("PATCH", "/api/settings", map[string]string{"name": ""}, &st); hostName(st) == "" || hostName(st) == "localhost" {
		t.Errorf("without a name it's called %q", hostName(st))
	}
}

// Apps can find out where to reach phoned from the same machine.
func TestNoteAddress(t *testing.T) {
	p := start(t)
	for ip, host := range map[string]string{"0.0.0.0": "127.0.0.1", "::": "127.0.0.1", "127.0.0.1": "127.0.0.1", "192.168.1.5": "192.168.1.5"} {
		if err := p.s.noteAddress(&net.TCPAddr{IP: net.ParseIP(ip), Port: 8689}); err != nil {
			t.Fatal(err)
		}
		want := config.Listening{Host: host, Port: 8689, Apps: [2]int{20000, 60000}}
		if at, err := config.ReadListening(); err != nil || at != want {
			t.Errorf("listening on %s: %+v, %v", ip, at, err)
		}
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
