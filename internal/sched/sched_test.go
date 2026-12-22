package sched

import (
	"slices"
	"testing"
	"time"

	"phoned/internal/config"
	"phoned/internal/state"
)

type starter []string

func (s *starter) Start(id string) error { *s = append(*s, id); return nil }

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestParse(t *testing.T) {
	now := at("2026-06-15T00:00:00Z")
	for _, c := range []struct{ schedule, zone, next string }{
		{"0 3 * * *", "Asia/Tokyo", "2026-06-15T18:00:00Z"},
		{"0 3 * * *", "America/New_York", "2026-06-15T07:00:00Z"},
		{"30 9 * * 1-5", "Asia/Kolkata", "2026-06-15T04:00:00Z"},
		{"0 3 * * *", "", "2026-06-15T03:00:00Z"}, // now is in UTC, like the server
		{" 0  3\t* * * ", "UTC", "2026-06-15T03:00:00Z"},
		{"CRON_TZ=Asia/Tokyo 0 3 * * *", "America/New_York", "2026-06-15T18:00:00Z"},
	} {
		s, err := Parse(state.App{Schedule: c.schedule, Zone: c.zone})
		if err != nil {
			t.Errorf("%q in %q: %v", c.schedule, c.zone, err)
		} else if got := s.Next(now); !got.Equal(at(c.next)) {
			t.Errorf("%q in %q: next is %s, not %s", c.schedule, c.zone, got.UTC(), c.next)
		}
	}
	for _, app := range []state.App{{Schedule: "often"}, {Schedule: "TZ=UTC"}, {Schedule: "CRON_TZ=UTC 0 3"}, {Schedule: ""},
		{Schedule: "TZ= 0 3 * *"}, {Schedule: "61 3 * * *"}, {Schedule: "0 3 * * *", Zone: "Mars/Base"}} {
		if _, err := Parse(app); err == nil {
			t.Errorf("%q in %q was accepted", app.Schedule, app.Zone)
		}
	}
}

func TestFireDue(t *testing.T) {
	t.Setenv("PHONED_DIR", t.TempDir())
	if err := config.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	store := state.NewStore()
	for _, a := range []state.App{
		{ID: "tokyo", Schedule: "0 3 * * *", Zone: "Asia/Tokyo"},
		{ID: "utc", Schedule: "0 3 * * *", Zone: "UTC"},
		{ID: "often", Schedule: "*/15 * * * *", Zone: "Asia/Kolkata"},
		{ID: "broken", Schedule: "TZ=UTC"}, // someone edited apps.json
		{ID: "never"},
	} {
		if err := store.Upsert(a); err != nil {
			t.Fatal(err)
		}
	}
	for minute, want := range map[string][]string{
		"2026-06-15T18:00:00Z": {"tokyo", "often"},
		"2026-06-15T03:00:00Z": {"utc", "often"},
		"2026-06-15T03:01:00Z": nil,
		"2026-06-15T03:15:00Z": {"often"},
	} {
		var got starter
		New(store, &got).FireDue(at(minute))
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("at %s: started %v, not %v", minute, got, want)
		}
	}
}
