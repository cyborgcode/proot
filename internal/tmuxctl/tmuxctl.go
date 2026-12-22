// Package tmuxctl wraps the tmux CLI. phoned never replaces tmux — it
// orchestrates it, so a user can always `tmux attach` as a fallback.
//
// Every call here starts a process, which is slow under proot, so callers
// that repeat (the dashboards) get everything they need from one call.
package tmuxctl

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// sep and rec delimit fields and records in -F output. They must be
// printable ASCII: tmux octal-escapes control characters in formats.
// Records start with rec instead of ending at a newline because a window's
// start command may itself contain newlines. Neither may end in ";", which
// tmux takes for the end of the command.
const (
	sep = "|;|"
	rec = "|>|"
)

// ViewPrefix names the throwaway sessions behind open browser terminals.
const ViewPrefix = "phoned-view-"

// Window is one tmux window, described by its active pane.
type Window struct {
	ID           string `json:"id"` // @n
	Session      string `json:"session"`
	Name         string `json:"name"`
	PaneID       string `json:"pane_id"` // %n
	PanePID      int    `json:"-"`
	Command      string `json:"command"` // what's in the foreground
	Dead         bool   `json:"dead,omitempty"`
	Path         string `json:"path"`
	StartCommand string `json:"start_command,omitempty"` // empty for a plain shell
}

// Check reports whether there is a tmux to work with. Inside proot-distro
// PATH ends with Termux's own programs, but its tmux doesn't count: it would
// open Termux's shells instead of this system's.
func Check() error {
	path, err := exec.LookPath("tmux")
	if _, e := os.Stat("/etc/os-release"); e == nil && strings.Contains(path, "/com.termux/") {
		err = exec.ErrNotFound
	}
	if err != nil {
		return errors.New("tmux is missing; install it with: apt install tmux")
	}
	return nil
}

// run always passes -u: in a non-UTF-8 locale, common inside a fresh proot
// distro, tmux would otherwise replace every non-ASCII character by "_".
func run(args ...string) (string, error) {
	out, err := exec.Command("tmux", append([]string{"-u"}, args...)...).CombinedOutput()
	s := strings.TrimRight(string(out), "\n")
	if err != nil {
		return s, fmt.Errorf("tmux %s: %v: %s", args[0], err, s)
	}
	return s, nil
}

// nothingOpen recognizes the ways tmux says that it isn't running, that it
// quit in the middle of this very call, or that it has no session. It normally
// quits with its last window, but it waits for its clients to leave. When one
// of them hangs it stays like that, and then only a new session gets it going
// again.
func nothingOpen(out string) bool {
	return strings.Contains(out, "no server running") ||
		strings.Contains(out, "error connecting") ||
		strings.Contains(out, "server exited") ||
		strings.Contains(out, "lost server") ||
		strings.Contains(out, "no sessions") ||
		strings.Contains(out, "no current target")
}

func format(fields ...string) string { return rec + strings.Join(fields, sep) + sep }

func records(out string, n int) [][]string {
	var recs [][]string
	for _, r := range strings.Split(out, rec) {
		if f := strings.Split(r, sep); len(f) > n {
			recs = append(recs, f[:n])
		}
	}
	return recs
}

// ListWindows returns every window on the server, without the ones that
// only exist because a browser is looking at them.
func ListWindows() ([]Window, error) {
	out, err := run("list-windows", "-a", "-F", format(
		"#{session_name}", "#{window_id}", "#{window_name}", "#{pane_id}", "#{pane_pid}",
		"#{pane_current_command}", "#{pane_dead}", "#{pane_current_path}", "#{pane_start_command}"))
	if err != nil {
		if nothingOpen(out) {
			return nil, nil
		}
		return nil, err
	}
	var wins []Window
	seen := map[string]bool{}
	for _, f := range records(out, 9) {
		if strings.HasPrefix(f[0], ViewPrefix) || seen[f[1]] {
			continue
		}
		seen[f[1]] = true
		pid, _ := strconv.Atoi(f[4])
		wins = append(wins, Window{
			Session: f[0], ID: f[1], Name: f[2], PaneID: f[3], PanePID: pid,
			Command: f[5], Dead: f[6] == "1", Path: f[7],
			// tmux wraps pane_start_command in double quotes.
			StartCommand: strings.TrimSuffix(strings.TrimPrefix(f[8], `"`), `"`),
		})
	}
	return wins, nil
}

// NewWindow starts cmd (a shell if empty) in a new background window,
// creating the session, and the tmux server, if needed.
func NewWindow(session, name, cwd string, cmd []string) (windowID string, err error) {
	opts := []string{"-P", "-F", "#{window_id}"}
	if name != "" {
		opts = append(opts, "-n", name)
	}
	if cwd != "" {
		opts = append(opts, "-c", cwd)
	}
	opts = append(opts, cmd...)

	creating.Lock() // or two at once would both try to create the session
	defer creating.Unlock()
	var out string
	for try := 0; ; try++ {
		out, err = run(append([]string{"new-window", "-d", "-t", "=" + session + ":"}, opts...)...)
		if err != nil && (nothingOpen(out) || strings.Contains(out, "can't find")) {
			var setup []string
			if nothingOpen(out) {
				setup = serverDefaults()
			}
			out, err = run(append(append(setup, "new-session", "-d", "-s", session), opts...)...)
		}
		if err == nil || try == 10 {
			break
		}
		// When the last window was closed just now, the server is on its way
		// out, and has several ways to say so.
		time.Sleep(30 * time.Millisecond)
	}
	if err != nil {
		if out != "" { // its own words
			err = errors.New(out)
		}
		return "", fmt.Errorf("tmux couldn't open a window: %w", err)
	}
	id := strings.TrimSpace(out)
	if !validWindow.MatchString(id) {
		return "", fmt.Errorf("unexpected tmux output: %q", out)
	}
	if userConfig() {
		// It may keep windows open after their program ended, which would
		// hide from us that it did.
		run("set-option", "-w", "-t", id, "remain-on-exit", "off")
	}
	return id, nil
}

var creating sync.Mutex

// userConfig reports whether the user has a tmux configuration.
func userConfig() bool {
	home, _ := os.UserHomeDir()
	for _, f := range []string{"/etc/tmux.conf", filepath.Join(home, ".tmux.conf"),
		filepath.Join(home, ".config/tmux/tmux.conf")} {
		if _, err := os.Stat(f); err == nil {
			return true
		}
	}
	return false
}

// serverDefaults configures a tmux server phoned is about to start. People
// with their own tmux config keep it.
func serverDefaults() []string {
	if userConfig() {
		return nil
	}
	args := []string{"start-server", ";"}
	if os.Getenv("LANG")+os.Getenv("LC_ALL")+os.Getenv("LC_CTYPE") == "" {
		args = append(args, "set-environment", "-g", "LANG", "C.UTF-8", ";")
	}
	term := "screen-256color"
	for _, d := range []string{"/usr/share/terminfo", "/lib/terminfo", "/etc/terminfo"} {
		if _, err := os.Stat(d + "/t/tmux-256color"); err == nil {
			term = "tmux-256color"
		}
	}
	return append(args,
		"set-option", "-g", "default-terminal", term, ";",
		"set-option", "-g", "history-limit", "5000", ";",
		// The default half second makes Esc feel broken in vim.
		"set-option", "-s", "escape-time", "10", ";")
}

var (
	validWindow = regexp.MustCompile(`^@\d+$`)
	validPane   = regexp.MustCompile(`^%\d+$`)
)

// ValidWindow guards ids that come from outside: they end up in tmux
// target arguments, which have a syntax of their own.
func ValidWindow(id string) bool { return validWindow.MatchString(id) }

func KillWindow(windowID string) error {
	if !ValidWindow(windowID) {
		return fmt.Errorf("invalid window %q", windowID)
	}
	_, err := run("kill-window", "-t", windowID)
	return err
}

// PaneWindow returns the window a pane is in. If cols isn't 0 it also makes
// the window that wide, until somebody looks at it.
func PaneWindow(paneID string, cols int) string {
	cmds := [][]string{{"display-message", "-p", "-t", paneID, "#{window_id}"}}
	if cols > 0 {
		cmds = append(cmds,
			[]string{"resize-window", "-t", paneID, "-x", strconv.Itoa(cols)},
			// That pinned the size. Let it follow the viewers again.
			[]string{"set-option", "-w", "-t", paneID, "window-size", "latest"})
	}
	out, _ := run(sequence(cmds...)...)
	id, _, _ := strings.Cut(out, "\n")
	if !ValidWindow(id) {
		return ""
	}
	return id
}

// Capture returns the visible screen plus the last `lines` of scrollback,
// with lines that wrapped on screen put back together.
func Capture(paneID string, lines int) (string, error) {
	return run("capture-pane", "-p", "-J", "-t", paneID, "-S", fmt.Sprintf("-%d", lines))
}

// LastLines returns the last line of text on each pane's screen, whole even
// if it wrapped, for all panes in a single tmux call.
func LastLines(paneIDs []string) map[string]string {
	var args []string
	for i, id := range paneIDs {
		if !validPane.MatchString(id) {
			continue
		}
		if len(args) > 0 {
			args = append(args, ";")
		}
		// Label by position: display-message would expand the % in an id.
		args = append(args, "display-message", "-p", rec+strconv.Itoa(i)+sep, ";",
			"capture-pane", "-p", "-J", "-t", id)
	}
	if len(args) == 0 {
		return nil
	}
	// On error (a pane closed meanwhile) tmux stops there; what came
	// before it is still good.
	out, _ := run(args...)
	lines := map[string]string{}
	for _, r := range strings.Split(out, rec) {
		n, screen, _ := strings.Cut(r, sep)
		if i, err := strconv.Atoi(n); err == nil && i < len(paneIDs) {
			lines[paneIDs[i]] = lastText(screen)
		}
	}
	return lines
}

func lastText(s string) string {
	lines := strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(lines[i]); t != "" {
			if r := []rune(t); len(r) > 160 {
				t = string(r[:160])
			}
			return t
		}
	}
	return ""
}

// History returns up to `lines` lines of a window's scrollback with colors,
// oldest first, not including the visible screen. alt reports that a
// full-screen program is up, which has no scrollback of its own.
func History(windowID string, lines int) (text string, alt bool, err error) {
	out, err := run("display-message", "-p", "-t", windowID, "#{alternate_on} #{history_size}", ";",
		"capture-pane", "-p", "-e", "-t", windowID, "-S", strconv.Itoa(-lines), "-E", "-1")
	if err != nil {
		return "", false, err
	}
	head, text, _ := strings.Cut(out, "\n")
	altOn, size, _ := strings.Cut(head, " ")
	if altOn == "1" {
		return "", true, nil
	}
	if size == "0" || size == "" {
		return "", false, nil // capture-pane would return the first screen line
	}
	return text, false, nil
}

// AttachCommand builds a tmux client that shows exactly one window in a
// session of its own: no status line, no prefix key, no effect on what
// other clients look at. The session disappears with the client, and the
// client exits when the window closes. That the session goes when nobody is
// attached is set before attaching: the client may be gone again by then.
func AttachCommand(windowID, view string, cols, rows int) *exec.Cmd {
	session := ViewPrefix + view
	args := []string{"-u"}
	if major, minor := version(); major > 3 || (major == 3 && minor >= 2) {
		// xterm.js can do all of these but tmux doesn't recognize it.
		args = append(args, "-T", "256,RGB,bpaste,mouse,strikethrough,usstyle,focus")
	}
	// Launched from inside tmux, $TMUX both names the server to use and
	// makes attaching refuse to run.
	if sock, _, ok := strings.Cut(os.Getenv("TMUX"), ","); ok {
		args = append(args, "-S", sock)
	}
	args = append(args, sequence(
		[]string{"new-session", "-d", "-s", session, "-x", strconv.Itoa(cols), "-y", strconv.Itoa(rows), "cat"},
		[]string{"link-window", "-k", "-s", windowID, "-t", session + ":^"},
		[]string{"set-option", "-t", session, "status", "off"},
		[]string{"set-option", "-t", session, "prefix", "None"},
		[]string{"set-option", "-t", session, "prefix2", "None"},
		[]string{"set-option", "-t", session, "mouse", "off"},
		[]string{"set-option", "-w", "-t", windowID, "window-size", "latest"},
		[]string{"set-option", "-t", session, "destroy-unattached", "on"},
		[]string{"attach-session", "-t", session},
	)...)

	cmd := exec.Command("tmux", args...)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "TMUX=") && !strings.HasPrefix(kv, "TMUX_PANE=") &&
			!strings.HasPrefix(kv, "TERM=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "TERM=xterm-256color")
	return cmd
}

// sequence joins commands into one tmux invocation.
func sequence(cmds ...[]string) []string {
	var args []string
	for i, c := range cmds {
		if i > 0 {
			args = append(args, ";")
		}
		args = append(args, c...)
	}
	return args
}

var (
	versionOnce  sync.Once
	major, minor int
)

func version() (int, int) {
	versionOnce.Do(func() {
		out, _ := exec.Command("tmux", "-V").Output()
		if m := regexp.MustCompile(`(\d+)\.(\d+)`).FindStringSubmatch(string(out)); m != nil {
			major, _ = strconv.Atoi(m[1])
			minor, _ = strconv.Atoi(m[2])
		}
	})
	return major, minor
}
