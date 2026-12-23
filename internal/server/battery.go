package server

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// battery knows how full the battery is. Most phones don't let apps read that
// from a file, so there it asks Termux's own command, which needs the app
// Termux:API. That takes a second or so, and forever if the app is missing.
// So it happens in the background, and only while somebody is looking.
type battery struct {
	dir     string        // where Linux describes the battery
	command string        // Termux's command
	timeout time.Duration // for the command

	mu       sync.Mutex
	asking   bool
	next     time.Time // when to ask again
	at       time.Time // when the answer came
	percent  int
	charging bool
}

const (
	batteryEvery = time.Minute
	batteryRetry = 5 * time.Minute  // after no answer
	batteryStale = 2 * batteryEvery // better none than an old one
)

var theBattery = &battery{dir: "/sys/class/power_supply/battery/", command: "termux-battery-status", timeout: 15 * time.Second}

// read never waits. ok is false if there is no battery, or no answer yet.
func (b *battery) read() (percent int, charging, ok bool) {
	if s, err := os.ReadFile(b.dir + "capacity"); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(string(s))); err == nil {
			st, _ := os.ReadFile(b.dir + "status")
			return n, isCharging(string(st)), true
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.asking && time.Now().After(b.next) {
		if path, err := exec.LookPath(b.command); err == nil {
			b.asking = true
			go b.ask(path)
		}
	}
	return b.percent, b.charging, !b.at.IsZero() && time.Since(b.at) < batteryStale
}

func (b *battery) ask(path string) {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path)
	// It's a script that starts others, and all of them have to go.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	percent, charging, ok := parseBattery(out)

	b.mu.Lock()
	defer b.mu.Unlock()
	b.asking = false
	if err != nil || !ok {
		b.next = time.Now().Add(batteryRetry)
		return
	}
	b.percent, b.charging, b.at = percent, charging, time.Now()
	b.next = b.at.Add(batteryEvery)
}

func parseBattery(out []byte) (percent int, charging, ok bool) {
	var v struct {
		Percentage   *int
		Level, Scale int
		Status       string
	}
	if json.Unmarshal(out, &v) != nil {
		return 0, false, false
	}
	switch {
	case v.Percentage != nil:
		percent = *v.Percentage
	case v.Scale > 0:
		percent = 100 * v.Level / v.Scale
	default:
		return 0, false, false
	}
	return percent, isCharging(v.Status), percent >= 0 && percent <= 100
}

func isCharging(status string) bool {
	s := strings.ToLower(strings.TrimSpace(status))
	return s == "charging" || s == "full"
}
