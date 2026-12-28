package server

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"phoned/internal/config"
	"phoned/internal/state"
)

func TestRestart(t *testing.T) {
	p := start(t)
	code := p.call("POST", "/api/apps", state.App{Name: "Steady", Cmd: "sleep 300"}, nil)
	if code/100 != 2 {
		t.Fatal(code)
	}
	p.status("steady", "running")
	term := p.terminal("app=steady")
	calls := make(chan []string, 2)
	p.s.up.exec = func(exe string, args, env []string) error {
		calls <- append([]string{exe, args[0]}, env...)
		return errors.New("not in a test")
	}
	if code := p.call("POST", "/api/restart", nil, nil); code != 200 {
		t.Fatal(code)
	}
	p.call("POST", "/api/restart", nil, nil) // an impatient second tap
	got := <-calls
	if exe, _ := os.Executable(); got[0] != exe || got[1] != os.Args[0] {
		t.Error("restarts as", got[:2])
	}
	if !strings.Contains(strings.Join(got, "\n"), "\nPHONED_BEFORE=test") {
		t.Error("doesn't say which version it was")
	}
	if len(p.s.terms.conns) != 0 {
		t.Error("terminals still open")
	}
	term.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		if _, _, err := term.ReadMessage(); err != nil {
			break
		}
	}
	p.wait("an explanation", func() bool {
		var u updateInfo
		p.call("GET", "/api/update", nil, &u)
		return u.Busy == "" && strings.Contains(u.Error, "not in a test")
	})
	if len(calls) != 0 {
		t.Error("restarted twice")
	}
	p.status("steady", "running")
	if p.call("POST", "/api/update", nil, nil) != 409 {
		t.Error("updates without anything newer")
	}
}

// After an update, what belongs to phoned itself has to follow.
func TestTakeOver(t *testing.T) {
	p := start(t)
	for _, a := range []state.App{
		{ID: "part", Name: "Part", Cmd: `: "$PHONED"; exec sleep 300`, Catalog: "part"},
		{ID: "other", Name: "Other", Cmd: "exec sleep 300", Catalog: "other"},
		{ID: "resting", Name: "Resting", Cmd: `: "$PHONED"; exec sleep 300`, Catalog: "resting", Boot: true},
	} {
		if err := p.s.sup.Store.Upsert(a); err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(config.AppDir(a.ID), 0o700)
		os.WriteFile(config.InstallMark(a.ID), nil, 0o600)
	}
	p.s.sup.Start("part")
	p.s.sup.Start("other")
	p.status("part", "running")
	p.status("other", "running")
	pid := func(id string) int { rs, _ := state.ReadRunState(id); return rs.PID }
	part, other := pid("part"), pid("other")

	p.s.afterStart("test") // the same version again
	time.Sleep(300 * time.Millisecond)
	if pid("part") != part {
		t.Error("restarted without an update")
	}
	p.s.afterStart("0.1.0")
	p.wait("a new run", func() bool { return pid("part") != part && p.app("part").Status == "running" })
	if pid("other") != other || p.app("resting").Status == "running" {
		t.Error("touched other apps")
	}
}

// The store's apps are updated together with phoned, and run again if they did.
func TestUpdateApps(t *testing.T) {
	p := start(t)
	p.s.sup.LookAgain = 50 * time.Millisecond
	kinds := map[string]string{"runs": `"kind": "service"`, "rests": `"kind": "service"`, "open": `"kind": "terminal"`,
		"asks": `"kind": "service", "interactive": true`, "breaks": `"kind": "service"`}
	write := func(id, version, script string) {
		dir := config.StoreDir() + "/" + id
		os.MkdirAll(dir, 0o755)
		os.WriteFile(dir+"/install.sh", []byte(script), 0o644)
		os.WriteFile(dir+"/app.json", []byte(`{"name": "`+id+`", "version": "`+version+`", "cmd": "sleep 300", `+kinds[id]+`}`), 0o644)
	}
	for id := range kinds {
		write(id, "1", "true")
		p.call("POST", "/api/store/"+id+"/install", nil, nil)
		p.status(id, "created")
		if id != "rests" {
			p.call("POST", "/api/apps/"+id+"/action", map[string]string{"action": "start"}, nil)
			p.status(id, "running")
		}
	}
	for id := range kinds {
		write(id, "2", map[bool]string{true: "exit 1", false: "sleep 0.2"}[id == "breaks"])
	}
	has := func(id string) string { a, _, _ := p.s.sup.Store.Get(id); return a.InstalledVersion() }

	p.s.afterStart("test") // only restarted
	time.Sleep(300 * time.Millisecond)
	if has("runs") != "1" {
		t.Error("updated without an update of phoned")
	}
	p.s.afterStart("0.1.0")
	p.wait("the updates", func() bool { return has("runs") == "2" && has("rests") == "2" })
	p.status("runs", "running")
	p.status("breaks", "install-failed")
	if s := p.app("rests").Status; s == "running" {
		t.Error("started what was stopped")
	}
	if has("asks") != "1" || p.app("asks").Status != "running" {
		t.Error("touched an app whose installer asks questions")
	}
	if has("open") != "1" || p.app("open").Status != "running" {
		t.Error("closed an open terminal")
	}
	p.call("POST", "/api/apps/open/action", map[string]string{"action": "stop"}, nil)
	p.wait("the update of what was open", func() bool { return has("open") == "2" })
}
