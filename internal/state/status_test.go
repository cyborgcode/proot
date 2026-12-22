package state

import (
	"os"
	"os/exec"
	"testing"
	"time"

	"phoned/internal/config"
	"phoned/internal/procstat"
)

func TestInspect(t *testing.T) {
	t.Setenv("PHONED_DIR", t.TempDir())
	if err := config.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	me := os.Getpid()
	start := procstat.StartTime(me)
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	gone := dead.Process.Pid
	ended := time.Now()
	code := func(n int) *int { return &n }

	for _, c := range []struct {
		name string
		rs   RunState
		stop bool
		want string
	}{
		{"both alive", RunState{PID: me, PIDStart: start, WrapperPID: me, WrapperStart: start}, false, StatusRunning},
		{"exit about to be recorded", RunState{PID: gone, WrapperPID: me, WrapperStart: start}, false, StatusRunning},
		{"vanished without a trace", RunState{PID: gone, WrapperPID: gone}, false, StatusKilled},
		// After a reboot the old pids can belong to anybody.
		{"pids reused by others", RunState{PID: me, PIDStart: start + 1, WrapperPID: me, WrapperStart: start + 1}, false, StatusKilled},
		{"shut down with the machine", RunState{PID: gone, WrapperPID: gone, EndedAt: &ended, Signal: "hangup", Closed: true}, false, StatusKilled},
		{"stopped, then shut down", RunState{PID: gone, WrapperPID: gone, EndedAt: &ended, Signal: "hangup", Closed: true}, true, StatusStopped},
		{"pids reused, in a file from 0.4", RunState{PID: me, WrapperPID: me}, false, StatusKilled},
		{"clean exit", RunState{PID: gone, WrapperPID: me, EndedAt: &ended, ExitCode: code(0)}, false, StatusExited},
		{"non-zero exit", RunState{PID: gone, WrapperPID: me, EndedAt: &ended, ExitCode: code(3)}, false, StatusCrashed},
		{"killed by a signal", RunState{PID: gone, EndedAt: &ended, ExitCode: code(-1), Signal: "segmentation fault"}, false, StatusCrashed},
		{"stopped by the user", RunState{PID: gone, EndedAt: &ended, ExitCode: code(-1), Signal: "terminated"}, true, StatusStopped},
		{"stopped, about to start again", RunState{PID: gone, EndedAt: &ended, ExitCode: code(-1), Signal: "terminated", Stopped: true}, false, StatusStopped},
		{"stopped, but killed before it was done", RunState{PID: gone, WrapperPID: gone}, true, StatusStopped},
		{"ctrl-c", RunState{PID: gone, EndedAt: &ended, ExitCode: code(-1), Signal: "interrupt"}, false, StatusStopped},
		{"ctrl-c, reported by a shell", RunState{PID: gone, EndedAt: &ended, ExitCode: code(130)}, false, StatusStopped},
		{"gave up restarting", RunState{PID: gone, EndedAt: &ended, ExitCode: code(1), Breaker: true}, false, StatusCrashLoop},
		{"installing", RunState{Phase: PhaseInstall, PID: me, PIDStart: start, WrapperPID: me, WrapperStart: start}, false, StatusInstalling},
		{"install failed", RunState{Phase: PhaseInstall, PID: gone, EndedAt: &ended, ExitCode: code(1)}, false, StatusInstallFailed},
		{"install interrupted by a reboot", RunState{Phase: PhaseInstall, PID: gone, WrapperPID: gone}, false, StatusInstallFailed},
	} {
		c.rs.ID = "x"
		if err := WriteRunState(&c.rs); err != nil {
			t.Fatal(err)
		}
		SetStopped("x", c.stop)
		if got := Inspect(App{ID: "x"}).Status; got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}

	// Store apps count as installed only once their files are there.
	RemoveRunState("x")
	app := App{ID: "x", Catalog: "files"}
	if got := Inspect(app).Status; got != StatusNotInstalled {
		t.Errorf("store app without files: got %s", got)
	}
	os.MkdirAll(config.AppDir("x"), 0o700)
	os.WriteFile(config.InstallMark("x"), []byte("1.2\n"), 0o600)
	if got := Inspect(app).Status; got != StatusCreated {
		t.Errorf("installed store app: got %s", got)
	}
}
