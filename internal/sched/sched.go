// Package sched fires scheduled apps. Each app may carry a 5-field cron
// expression; at every matching minute the scheduler starts the app unless
// it is already running. Typical use: a scraper with autorestart off and
// schedule "0 3 * * *" runs nightly, exits cleanly, and waits in its pane
// until the next firing.
package sched

import (
	"errors"
	"strings"
	"time"
	_ "time/tzdata" // a bare Debian doesn't know any time zones

	"github.com/robfig/cron/v3"

	"phoned/internal/state"
)

var parser = cron.NewParser(
	cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// Parse reads app's schedule: five cron fields, in the app's time zone.
func Parse(app state.App) (cron.Schedule, error) {
	f := strings.Fields(app.Schedule)
	if len(f) < 5 { // also keeps the parser from tripping over a lone "TZ=UTC"
		return nil, errors.New("it needs five parts, like 0 3 * * * for every day at 3:00")
	}
	if app.Zone != "" && !strings.Contains(f[0], "=") {
		f = append([]string{"CRON_TZ=" + app.Zone}, f...)
	}
	return parser.Parse(strings.Join(f, " "))
}

type Starter interface {
	Start(id string) error
}

type Scheduler struct {
	store   *state.Store
	starter Starter
	now     func() time.Time // swapped in tests
}

func New(store *state.Store, starter Starter) *Scheduler {
	return &Scheduler{store: store, starter: starter, now: time.Now}
}

// Run blocks; call in a goroutine. It sleeps to each minute boundary and
// fires whatever matches — no per-app timers to leak or resync.
func (s *Scheduler) Run() {
	for {
		now := s.now()
		next := now.Truncate(time.Minute).Add(time.Minute)
		time.Sleep(next.Sub(now) + 500*time.Millisecond)
		s.FireDue(next)
	}
}

// FireDue starts every scheduled app whose cron expression matches the
// given minute. Exposed for tests.
func (s *Scheduler) FireDue(minute time.Time) {
	apps, err := s.store.Load()
	if err != nil {
		return
	}
	minute = minute.Truncate(time.Minute)
	for _, app := range apps {
		if app.Schedule == "" {
			continue
		}
		sched, err := Parse(app)
		if err != nil {
			continue
		}
		// The expression matches this minute iff Next from one second
		// before lands exactly on it.
		if !sched.Next(minute.Add(-time.Second)).Equal(minute) {
			continue
		}
		s.starter.Start(app.ID) // does nothing if it's already running
	}
}
