package tmuxctl

import (
	"sync"
	"testing"
)

// tmux quits with its last window, whoever happens to be asking it something.
func TestListWindowsWhileTmuxComesAndGoes(t *testing.T) {
	if err := Check(); err != nil {
		t.Skip(err)
	}
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	var asking sync.WaitGroup
	done := make(chan struct{})
	for range 4 {
		asking.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				if _, err := ListWindows(); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	for range 40 {
		if _, err := NewWindow("phoned", "brief", "", []string{"true"}); err != nil {
			t.Error(err)
			break
		}
	}
	close(done)
	asking.Wait()
}
