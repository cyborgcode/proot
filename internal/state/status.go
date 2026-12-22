package state

import "phoned/internal/procstat"

// Status values surfaced to the UI.
const (
	StatusCreated       = "created"        // defined, ready, never launched
	StatusRunning       = "running"        //
	StatusExited        = "exited"         // clean exit
	StatusCrashed       = "crashed"        // non-zero exit or signal
	StatusCrashLoop     = "crashloop"      // circuit breaker tripped
	StatusStopped       = "stopped"        // a person stopped it
	StatusKilled        = "killed"         // didn't end by itself: the system closed it
	StatusNotInstalled  = "not-installed"  // store app whose files are missing
	StatusInstalling    = "installing"     //
	StatusInstallFailed = "install-failed" //
)

// Live is an app's state right now.
type Live struct {
	Status string
	Run    *RunState // nil if it never ran
	// Child and Wrapper report which of the two processes exist. The
	// wrapper outlives the app and keeps its window open.
	Child, Wrapper bool
}

// Inspect works out an app's state from its state file and the process
// table alone. It deliberately doesn't ask tmux: this runs every couple of
// seconds, and starting a process under proot costs far more than reading
// a few small files.
func Inspect(app App) Live {
	rs, err := ReadRunState(app.ID)
	if err != nil || rs == nil {
		if !app.Installed() {
			return Live{Status: StatusNotInstalled}
		}
		return Live{Status: StatusCreated}
	}
	l := Live{
		Run:     rs,
		Child:   rs.Procs().Alive(),
		Wrapper: procstat.Alive(rs.WrapperPID, rs.WrapperStart),
	}
	if rs.WrapperStart == 0 { // recorded by phoned 0.4: look closer
		l.Wrapper = l.Wrapper && procstat.HasArg(rs.WrapperPID, app.ID)
	}
	clean := rs.ExitCode != nil && *rs.ExitCode == 0 && rs.Signal == ""
	// Without an end time the app is running as long as either process
	// exists; if only the wrapper does, it's about to record the exit.
	active := rs.EndedAt == nil && (l.Child || l.Wrapper)

	if rs.Phase == PhaseInstall {
		switch {
		case active:
			l.Status = StatusInstalling
		case clean && app.Installed():
			l.Status = StatusCreated
		default:
			l.Status = StatusInstallFailed
		}
		return l
	}
	switch {
	case active:
		l.Status = StatusRunning
	case !app.Installed():
		l.Status = StatusNotInstalled
	case rs.Breaker:
		l.Status = StatusCrashLoop
	case rs.Stopped, IsStopped(app.ID), Interrupted(rs.ExitCode, rs.Signal):
		l.Status = StatusStopped
	case rs.EndedAt == nil, rs.Closed:
		l.Status = StatusKilled
	case clean:
		l.Status = StatusExited
	default:
		l.Status = StatusCrashed
	}
	return l
}

// Interrupted reports whether an exit was someone pressing Ctrl-C, which is
// a person's decision and not a crash.
func Interrupted(code *int, signal string) bool {
	return signal == "interrupt" || (signal == "" && code != nil && *code == 130)
}
