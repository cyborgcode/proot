// Package runner implements `phoned run --id <id>` — the wrapper that
// every managed app runs inside of. It is the only writer of the app's
// runtime state file, which is what makes the agent/wrapper split race-free:
// the agent can die and the wrapper keeps recording faithfully.
//
// The wrapper also keeps the window open after the app fails (showing the
// exit status and a restart prompt) instead of letting it vanish along with
// the last error output, and implements the auto-restart policy locally so
// supervision works even with no agent running.
//
// With --install it runs the app's store install script the same way, so an
// install can be watched, can ask questions, and leaves its error on screen.
package runner

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"

	"phoned/internal/catalog"
	"phoned/internal/config"
	"phoned/internal/procstat"
	"phoned/internal/state"
	"phoned/internal/tmuxctl"
)

const (
	breakerWindow = 2 * time.Minute
	breakerCount  = 5
	goodRun       = 60 * time.Second // a child that lived this long resets backoff
	maxBackoff    = 60 * time.Second
	crashLines    = 200
)

type wrapper struct {
	id       string
	store    *state.Store
	paneID   string
	windowID string
	tty      *term.State // as the window started, to clean up after apps

	// poke wakes waitKey: the agent sends SIGUSR1 for "look at the flags".
	pokeR, pokeW int
	closing      atomic.Bool // the window is going away and we with it

	mu sync.Mutex // guards rs between main loop and signal handler
	rs *state.RunState
}

// Main is the entry point for `phoned run`. The caller exits with its result.
func Main(args []string) int {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	id := fs.String("id", "", "app id (from apps.json)")
	dir := fs.String("dir", "", "phoned state directory (overrides PHONED_DIR)")
	install := fs.Bool("install", false, "run the app's store installer instead of the app")
	cols := fs.Int("cols", 0, "make the window this wide")
	fs.Parse(args)
	if *dir != "" {
		os.Setenv("PHONED_DIR", *dir)
	}
	if !state.ValidID(*id) {
		fmt.Fprintf(os.Stderr, "phoned run: invalid app id %q\n", *id)
		return 2
	}
	if err := config.EnsureDirs(); err != nil {
		fmt.Fprintf(os.Stderr, "phoned run: %v\n", err)
		return 1
	}
	w := &wrapper{id: *id, store: state.NewStore(), paneID: os.Getenv("TMUX_PANE")}
	if w.paneID != "" {
		w.windowID = tmuxctl.PaneWindow(w.paneID, *cols)
	}
	w.tty, _ = term.GetState(int(os.Stdin.Fd()))

	var p [2]int
	if err := unix.Pipe2(p[:], unix.O_CLOEXEC|unix.O_NONBLOCK); err != nil {
		fmt.Fprintf(os.Stderr, "phoned run: %v\n", err)
		return 1
	}
	w.pokeR, w.pokeW = p[0], p[1]

	sig := make(chan os.Signal, 4)
	signal.Notify(sig, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT, syscall.SIGUSR1)
	go func() {
		for s := range sig {
			switch s {
			case syscall.SIGUSR1:
				w.poke()
			case syscall.SIGINT:
				// The app has the terminal while it runs, so this Ctrl-C was
				// pressed between two runs.
				if !*install {
					w.stop()
				}
			case syscall.SIGHUP, syscall.SIGTERM:
				// The window is going away: someone closed it, or the whole
				// machine is shutting down. Take the app along, and note
				// that it wasn't the app's doing.
				w.closing.Store(true)
				w.signalRun(func(r procstat.Run) { r.Signal(syscall.SIGTERM) })
				w.recordEnd(nil, s.(syscall.Signal).String(), func(rs *state.RunState) {
					rs.Closed, rs.Stopped = true, state.IsStopped(w.id)
				})
				os.Exit(1)
			}
		}
	}()

	if *install {
		return w.install()
	}
	return w.loop()
}

// result is how a child ended.
type result struct {
	code        int
	signal      string
	interrupted bool // Ctrl-C: someone wanted it gone
	dur         time.Duration
}

func (r result) failed() bool { return (r.code != 0 || r.signal != "") && !r.interrupted }

func (r result) String() string {
	switch {
	case r.interrupted:
		return "interrupted"
	case r.signal != "":
		return "terminated by signal " + r.signal
	case r.code == 0:
		return "exited cleanly (code 0)"
	}
	return fmt.Sprintf("\x1b[31mcrashed (code %d)\x1b[0m", r.code)
}

func (w *wrapper) loop() int {
	backoffN, restarts := 0, 0
	var launches []time.Time
	manual := func() { backoffN, restarts, launches = 0, 0, nil }
	for {
		app, ok, err := w.store.Get(w.id)
		if err != nil || !ok {
			w.printf("app %q not found in apps.json (%v) — press q to close", w.id, err)
			if !w.waitKey(0) {
				return 1
			}
			continue
		}
		launches = append(launches, time.Now())

		res := w.runChild(app, "", app.Cmd, restarts)
		stopped := state.IsStopped(w.id)
		if state.TakeRestart(w.id) {
			manual()
			continue
		}
		if res.dur >= goodRun {
			backoffN = 0
		}
		if res.failed() && !stopped {
			w.captureCrash() // before recording the end, so the log is there when the UI asks
		}
		tripped := !stopped && recent(launches) >= breakerCount &&
			(app.Autorestart == "always" || (app.Autorestart == "on-crash" && res.failed()))
		w.recordEnd(&res.code, res.signal, func(rs *state.RunState) {
			rs.Stopped, rs.Breaker = stopped, tripped
		})

		switch {
		case stopped:
			w.printf("stopped — press r to start, q to close")
			if !w.waitKey(0) {
				return 0
			}
			manual()
		case tripped:
			w.printf("crash loop: %d starts in %s — giving up. press r to retry, q to close",
				breakerCount, breakerWindow)
			if !w.waitKey(0) {
				return 1
			}
			manual()
		case app.Autorestart == "always" || (app.Autorestart == "on-crash" && res.failed()):
			backoffN++
			restarts++
			delay := min(time.Duration(1<<min(backoffN-1, 6))*time.Second, maxBackoff)
			w.printf("%s — restarting in %s (r = now, q = close)", res, delay)
			if !w.waitKey(delay) {
				return 0
			}
		case app.EffectiveKind() == state.KindTerminal && !res.failed():
			return 0 // quitting a terminal app closes it, like any app
		default:
			w.printf("%s — press r to restart, q to close", res)
			if !w.waitKey(0) {
				return 0
			}
			manual()
		}
	}
}

func recent(launches []time.Time) int {
	n := 0
	for _, t := range launches {
		if time.Since(t) < breakerWindow {
			n++
		}
	}
	return n
}

// install runs the store's install script until it succeeds or the user
// gives up.
func (w *wrapper) install() int {
	for {
		app, ok, err := w.store.Get(w.id)
		if err != nil || !ok {
			fmt.Fprintf(os.Stderr, "phoned run: no such app %q\n", w.id)
			return 1
		}
		entry, ok := catalog.Get(app.Catalog)
		if !ok {
			fmt.Fprintf(os.Stderr, "phoned run: %q is not in the store\n", app.Catalog)
			return 1
		}
		if entry.Problem != "" { // someone is working on it
			fmt.Fprintf(os.Stderr, "phoned run: %s\n", entry.Problem)
			return 1
		}
		script, err := w.prepareInstall(app, entry)
		if err != nil {
			fmt.Fprintf(os.Stderr, "phoned run: %v\n", err)
			return 1
		}
		res := w.runChild(app, state.PhaseInstall, "exec sh "+shellQuote(script), 0)
		if res.code == 0 && res.signal == "" {
			if err := os.WriteFile(config.InstallMark(app.ID), []byte(entry.Version+"\n"), 0o600); err != nil {
				fmt.Fprintf(os.Stderr, "phoned run: %v\n", err)
				res.code = 1
			}
		}
		if res.code != 0 || res.signal != "" {
			w.captureCrash()
		}
		w.recordEnd(&res.code, res.signal)
		if res.code == 0 && res.signal == "" {
			return 0
		}
		w.printf("%s could not be installed — press r to try again, q to close", app.Name)
		if !w.waitKey(0) {
			return 1
		}
	}
}

func (w *wrapper) prepareInstall(app state.App, entry catalog.Entry) (string, error) {
	dir := config.AppDir(app.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	// Until the script succeeds the app doesn't count as installed. The
	// env file is the script's to write.
	os.Remove(config.InstallMark(app.ID))
	os.Remove(config.EnvFile(app.ID))
	if err := entry.CopyFiles(dir); err != nil {
		return "", err
	}
	script := filepath.Join(dir, ".install.sh")
	return script, os.WriteFile(script, []byte(entry.Script), 0o700)
}

// runChild launches a command line and blocks until it exits, keeping the
// state file current. Recording the end is left to the caller.
func (w *wrapper) runChild(app state.App, phase, line string, restarts int) result {
	switch {
	case phase == state.PhaseInstall:
		fmt.Printf("\x1b[2mInstalling %s\x1b[0m\r\n", app.Name)
	case app.EffectiveKind() != state.KindTerminal: // those get a clean screen
		fmt.Printf("\x1b[2m$ %s\x1b[0m\r\n", app.Cmd)
	}

	if _, err := os.Stat(config.EnvFile(app.ID)); err == nil && phase == "" {
		line = ". " + shellQuote(config.EnvFile(app.ID)) + "\n" + line
	}
	// Whatever a killed app left behind would block the next start: its
	// socket, or children that still hold its port.
	w.signalRun(func(r procstat.Run) { r.Terminate(2 * time.Second) })
	os.Remove(config.SockFile(app.ID))

	cmd := exec.Command("sh", "-c", line)
	cmd.Dir = expandHome(app.Cwd)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = os.Environ()
	if os.Getenv("LANG")+os.Getenv("LC_ALL")+os.Getenv("LC_CTYPE") == "" {
		cmd.Env = append(cmd.Env, "LANG=C.UTF-8") // or accents and boxes turn to junk
	}
	if exe, err := os.Executable(); err == nil {
		cmd.Env = append(cmd.Env, "PHONED="+exe)
	}
	for k, v := range app.Vars() {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	for k, v := range app.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	if w.tty != nil {
		// The app gets the terminal to itself: Ctrl-C reaches it and not
		// this wrapper, which has to survive to report what happened.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Foreground: true, Ctty: int(os.Stdin.Fd())}
	}
	start := time.Now()
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "[phoned] failed to start: %v\r\n", err)
		w.recordStart(0, phase, restarts)
		return result{code: 127}
	}
	state.TakeRestart(w.id) // this is the run that was asked for
	w.recordStart(cmd.Process.Pid, phase, restarts)
	if phase == "" && state.IsStopped(w.id) {
		// Someone pressed Stop while it was being launched, when there
		// was no process yet that the agent could have signalled.
		go w.rs.Procs().Terminate(5 * time.Second)
	}

	err := cmd.Wait()
	if w.closing.Load() {
		// The signal handler is recording this and about to exit. Starting
		// anything now would leave it frozen forever under proot.
		select {}
	}
	w.reclaimTerminal()
	res := result{dur: time.Since(start)}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			res.signal = ws.Signal().String()
		}
		res.code = ee.ExitCode()
	} else if err != nil {
		res.code = 1
	}
	res.interrupted = state.Interrupted(&res.code, res.signal)
	return res
}

// reclaimTerminal takes the foreground back and undoes whatever a killed
// full-screen app left behind, or its error would be unreadable.
func (w *wrapper) reclaimTerminal() {
	if w.tty == nil {
		return
	}
	fd := int(os.Stdin.Fd())
	signal.Ignore(syscall.SIGTTOU) // we're in the background until this succeeds
	unix.IoctlSetPointerInt(fd, unix.TIOCSPGRP, unix.Getpgrp())
	term.Restore(fd, w.tty)
	signal.Reset(syscall.SIGTTOU)
	fmt.Print("\x1b[?1049l\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1006l\x1b[?2004l\x1b[?1l\x1b>\x1b[?25h\x1b[0m")
}

// stop does what the agent does when someone presses Stop. Flag first, look
// second: a run that is just beginning can't be missed.
func (w *wrapper) stop() {
	state.SetStopped(w.id, true)
	state.TakeRestart(w.id)
	go w.signalRun(func(r procstat.Run) { r.Terminate(5 * time.Second) })
	w.poke() // it may be waiting to restart
}

// signalRun reaches everything the last run started, even what outlived it.
func (w *wrapper) signalRun(do func(procstat.Run)) {
	w.mu.Lock()
	rs := w.rs
	w.mu.Unlock()
	if rs != nil && rs.PID > 0 {
		do(rs.Procs())
	}
}

func (w *wrapper) recordStart(pid int, phase string, restarts int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.rs = &state.RunState{
		ID: w.id, Proto: state.WrapperProto, Phase: phase,
		PID: pid, PIDStart: procstat.StartTime(pid),
		WrapperPID: os.Getpid(), WrapperStart: procstat.StartTime(os.Getpid()),
		WindowID: w.windowID, PaneID: w.paneID,
		StartedAt: time.Now(), Restarts: restarts,
	}
	state.WriteRunState(w.rs)
}

func (w *wrapper) recordEnd(exitCode *int, sigName string, more ...func(*state.RunState)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.rs == nil || w.rs.EndedAt != nil {
		return
	}
	now := time.Now()
	w.rs.EndedAt = &now
	w.rs.ExitCode = exitCode
	w.rs.Signal = sigName
	for _, fn := range more {
		fn(w.rs)
	}
	state.WriteRunState(w.rs)
}

// recordStopped notes that the restart that was coming up is called off.
func (w *wrapper) recordStopped() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.rs != nil {
		w.rs.Stopped = true
		state.WriteRunState(w.rs)
	}
}

// captureCrash snapshots the pane's last lines — the app's "last words".
func (w *wrapper) captureCrash() {
	if w.paneID == "" {
		return
	}
	if out, err := tmuxctl.Capture(w.paneID, crashLines); err == nil {
		os.WriteFile(config.CrashFile(w.id), []byte(strings.TrimRight(out, "\n ")+"\n"), 0o600)
	}
}

// waitKey blocks until someone wants the app started again: 'r' in the
// terminal, or a request from the agent. It returns false for 'q'. With
// timeout > 0 it also returns true when that has passed.
func (w *wrapper) waitKey(timeout time.Duration) bool {
	fd := int(os.Stdin.Fd())
	if old, err := term.MakeRaw(fd); err == nil {
		defer term.Restore(fd, old)
	}
	var deadline time.Time
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	for {
		// Drain first, look second: a request made in between is found now
		// or wakes the poll below.
		w.drainPokes()
		if !deadline.IsZero() && state.IsStopped(w.id) {
			w.recordStopped() // Stop calls off the restart that was coming
			w.printf("stopped — press r to start, q to close")
			deadline = time.Time{}
		}
		if state.TakeRestart(w.id) {
			return true
		}
		// Go keeps fd 0 in blocking mode, so timeouts need poll(2).
		ms := -1
		if !deadline.IsZero() {
			if ms = int(time.Until(deadline).Milliseconds()) + 1; ms <= 0 {
				return true
			}
		}
		pfd := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}, {Fd: int32(w.pokeR), Events: unix.POLLIN}}
		if n, err := unix.Poll(pfd, ms); err != nil || n == 0 || pfd[0].Revents == 0 {
			continue
		}
		var b [1]byte
		if n, err := unix.Read(fd, b[:]); err != nil || n == 0 {
			return false // the terminal is gone
		}
		switch b[0] {
		case 'r', 'R':
			state.SetStopped(w.id, false)
			return true
		case 'q', 'Q':
			return false
		case 3: // Ctrl-C calls off the restart too
			if !deadline.IsZero() {
				state.SetStopped(w.id, true)
			}
		}
	}
}

func (w *wrapper) poke() { unix.Write(w.pokeW, []byte{1}) }

func (w *wrapper) drainPokes() {
	var b [16]byte
	for {
		if n, err := unix.Read(w.pokeR, b[:]); err != nil || n <= 0 {
			return
		}
	}
}

func (w *wrapper) printf(format string, args ...any) {
	fmt.Printf("\r\n\x1b[7m[phoned]\x1b[0m "+format+"\r\n", args...)
}

func expandHome(dir string) string {
	if dir == "" || dir == "~" {
		return config.Home()
	}
	if rest, ok := strings.CutPrefix(dir, "~/"); ok {
		return filepath.Join(config.Home(), rest)
	}
	return dir
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
