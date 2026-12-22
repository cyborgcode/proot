// Package view attaches a browser terminal to a tmux window through a real
// pseudo-terminal. tmux draws the screen, so any program looks right from
// the first byte, and keystrokes travel over an open connection instead of
// starting a tmux process each.
package view

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/creack/pty"

	"phoned/internal/tmuxctl"
)

type View struct {
	pty *os.File
	cmd *exec.Cmd
}

// Open shows windowID on a new terminal of the given size.
func Open(windowID string, cols, rows int) (*View, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	cmd := tmuxctl.AttachCommand(windowID, hex.EncodeToString(b), cols, rows)
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
	if err != nil {
		return nil, err
	}
	return &View{pty: f, cmd: cmd}, nil
}

func (v *View) Read(p []byte) (int, error)  { return v.pty.Read(p) }
func (v *View) Write(p []byte) (int, error) { return v.pty.Write(p) }

func (v *View) Resize(cols, rows int) error {
	return pty.Setsize(v.pty, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
}

// Close hangs up the tmux client, which takes its session with it. The
// window and the program in it keep running.
func (v *View) Close() {
	// Closing our end isn't enough: a pending Read keeps it open until the
	// client goes away.
	v.cmd.Process.Signal(syscall.SIGHUP)
	v.pty.Close()
	done := make(chan struct{})
	go func() { v.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		v.cmd.Process.Signal(syscall.SIGKILL)
		<-done
	}
}
