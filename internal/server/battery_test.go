package server

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestBattery(t *testing.T) {
	dir := t.TempDir() + "/"
	b := &battery{dir: dir, command: dir + "status-command", timeout: 300 * time.Millisecond}
	command := func(script string) {
		t.Helper()
		if err := os.WriteFile(b.command, []byte("#!/bin/sh\necho x >>"+dir+"asked\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	settled := func() {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			b.mu.Lock()
			asking := b.asking
			b.mu.Unlock()
			if !asking {
				return
			}
			if time.Now().After(end) {
				t.Fatal("still asking")
			}
		}
	}
	expect := func(what string, percent int, charging, ok bool) {
		t.Helper()
		if p, c, o := b.read(); o != ok || ok && (p != percent || c != charging) {
			t.Errorf("%s: %d %v %v", what, p, c, o)
		}
	}
	expect("without the command", 0, false, false)

	// Without the app Termux:API, the command never ends.
	command("sleep 60 & echo $! >" + dir + "child\nwait\n")
	began := time.Now()
	expect("while asking", 0, false, false)
	if d := time.Since(began); d > 200*time.Millisecond {
		t.Errorf("it kept everybody waiting for %s", d)
	}
	settled()
	expect("no answer", 0, false, false)
	s, _ := os.ReadFile(filepath.Join(dir, "child"))
	pid, _ := strconv.Atoi(strings.TrimSpace(string(s)))
	for end := time.Now().Add(2 * time.Second); pid > 0 && syscall.Kill(pid, 0) == nil && time.Now().Before(end); {
		if st, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); strings.Contains(string(st), ") Z ") {
			break
		}
		time.Sleep(10 * time.Millisecond)
		if time.Now().After(end) {
			t.Error("what it started is still running")
		}
	}

	command(`echo '{"health": "GOOD", "status": "CHARGING", "temperature": 25.5, "percentage": 81}'` + "\n")
	b.next = time.Time{}
	b.read()
	settled()
	for range 5 {
		expect("answered", 81, true, true)
	}
	if n, _ := os.ReadFile(dir + "asked"); string(n) != "x\nx\n" {
		t.Errorf("asked too often: %q", n)
	}
	b.at = time.Now().Add(-time.Hour)
	expect("an old answer", 0, false, false)

	os.WriteFile(dir+"capacity", []byte("55\n"), 0o644)
	os.WriteFile(dir+"status", []byte("Discharging\n"), 0o644)
	expect("from the file", 55, false, true)

	for out, want := range map[string]int{
		`{"level": 40, "scale": 50, "status": "NOT_CHARGING"}`: 80, `{"percentage": 0}`: 0,
		`{"percentage": 101}`: -1, `{}`: -1, ``: -1, `Termux:API is missing`: -1,
	} {
		p, c, ok := parseBattery([]byte(out))
		if ok != (want >= 0) || ok && p != want || c {
			t.Errorf("%s: %d %v %v", out, p, c, ok)
		}
	}
}
