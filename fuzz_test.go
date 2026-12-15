package cron_test

import (
	"testing"
	"time"
	_ "time/tzdata"

	"braid.services/cron"
)

// Zones where a day is not always 24 hours: clocks go forward and back by an
// hour, by half an hour (Lord Howe) or by most of a day (Kwajalein).
var fuzzZones = []string{
	"UTC", "America/New_York", "Europe/London", "Australia/Lord_Howe",
	"Asia/Kathmandu", "America/Santiago", "Pacific/Chatham", "Pacific/Kwajalein",
}

// A spec comes from a person, or a file, and a time from anywhere: Parse
// must refuse what it cannot read and never panic, and what Next finds must
// be a minute the schedule names, after the time asked about, with none
// that it names in between.
func FuzzParse(f *testing.F) {
	for _, spec := range []string{
		"* * * * *", "*/15 * * * *", "5/20 * * * *", "0,30 9-10 * * *", "0 9-17/4 * * MON-FRI",
		"0 0 L * *", "0 0 1,L 2 *", "0 12 * * 5L", "30 2 * * 0#2", "0 0 29 2 *", "0 0 30 2 *",
		"@yearly", "@hourly", "@reboot", "", "* * * *", "60 * * * *", "1-0 * * * *", "*/0 * * * *",
		"0 0 * * 7", "0 0 * JAN-DEC SUN-SAT", "59 23 31 12 *", "0 2 * * *",
		// Steps near the largest int, which must not wrap around.
		"1/9223372036854775807 * * * *", "* 1/9223372036854775807 * * *", "* * 2/9223372036854775807 * *",
		"* * * 3/9223372036854775807 *", "* * * * 1/9223372036854775807", "59/9223372036854775806 * * * *",
	} {
		f.Add(spec, int64(0), uint8(0))
		f.Add(spec, int64(1_000_000), uint8(1))
	}
	f.Fuzz(func(t *testing.T, spec string, minutes int64, zone uint8) {
		s, err := cron.Parse(spec)
		if err != nil {
			if s != nil {
				t.Fatal("Parse returned a schedule and an error")
			}
			return
		}
		if s.String() != spec {
			t.Fatalf("String %q, parsed from %q", s.String(), spec)
		}
		loc, err := time.LoadLocation(fuzzZones[int(zone)%len(fuzzZones)])
		if err != nil {
			t.Fatal(err)
		}
		// Anywhere in the four centuries from 1900, to the second.
		const span = 400 * 365 * 24 * 60
		minutes %= span
		if minutes < 0 {
			minutes += span
		}
		from := time.Date(1900, 1, 1, 0, 0, 0, 0, loc).Add(time.Duration(minutes)*time.Minute + time.Duration(minutes%60)*time.Second)

		next := s.Next(from)
		if next.IsZero() {
			return
		}
		switch {
		case !next.After(from):
			t.Fatalf("%q: Next(%v) = %v, not after it", spec, from, next)
		case next.Second() != 0 || next.Nanosecond() != 0:
			t.Fatalf("%q: Next(%v) = %v, not on a minute", spec, from, next)
		case next.Location() != loc:
			t.Fatalf("%q: Next(%v) = %v, in another location", spec, from, next)
		}
		// Asked again from any instant before it, Next finds it again: it
		// skipped no minute the schedule names. The minute before is the
		// likeliest to show one.
		for _, back := range []time.Duration{time.Nanosecond, time.Minute, time.Hour, 24 * time.Hour} {
			if at := next.Add(-back); !at.Before(from) {
				if again := s.Next(at); !again.Equal(next) {
					t.Fatalf("%q: Next(%v) = %v, but Next(%v) = %v", spec, from, next, at, again)
				}
			}
		}
		// And the one after it is later still.
		if after := s.Next(next); !after.IsZero() && !after.After(next) {
			t.Fatalf("%q: Next(%v) = %v, not after it", spec, next, after)
		}
	})
}

// Parse's doc read apart from Parse, and a walk minute by minute that the
// reading names: Parse must refuse what the doc names no schedule by and
// read the rest, and Next must find the first minute the walk does, within
// the forty days it walks.
// Guards I01.
func FuzzNext(f *testing.F) {
	for _, tc := range []struct {
		spec string
		from time.Time
		zone uint8 // in fuzzZones
	}{
		{"* * * * *", time.Date(2026, 9, 28, 10, 7, 30, 0, time.UTC), 0},
		{"0 12 1,15 * 1", time.Date(2026, 9, 28, 13, 0, 0, 0, time.UTC), 0},
		{"0 12 */2 * 1", time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), 0},
		{"0 0 * * fri#2", time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), 0},
		{"0 0 * * 5L,1#5", time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), 0},
		{"0 0 L * *", time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC), 0},
		{"0 0 29 2 *", time.Date(2028, 2, 1, 0, 0, 0, 0, time.UTC), 0},
		// New York's clocks going back, and forward.
		{"30 1 * * *", time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC), 1},
		{"*/15 1 * * *", time.Date(2026, 11, 1, 5, 20, 0, 0, time.UTC), 1},
		{"*/15 1 * * *", time.Date(2026, 11, 1, 5, 50, 0, 0, time.UTC), 1}, // between the two 01:00s
		{"30 2 * * *", time.Date(2027, 3, 13, 12, 0, 0, 0, time.UTC), 1},
		// Lord Howe's go back and forward by half an hour.
		{"15,45 1 * * *", time.Date(2027, 4, 3, 12, 0, 0, 0, time.UTC), 3},
		{"15,45 2 * * *", time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC), 3},
		{"45 3 * * *", time.Date(2026, 9, 26, 12, 15, 0, 0, time.UTC), 6},
		{"0 18 * * *", time.Date(1969, 10, 1, 5, 59, 0, 0, time.UTC), 7},
		// Santiago's go forward at midnight.
		{"0 0 * * *", time.Date(2026, 9, 5, 0, 0, 0, 0, time.UTC), 5},
		{"59 23 * * *", time.Date(2027, 4, 3, 0, 0, 0, 0, time.UTC), 5},
		{"@hourly", time.Date(2026, 9, 28, 10, 7, 0, 0, time.UTC), 4},
		{"0 0 1 JAN-mar,jul SUN-sat", time.Date(2026, 9, 28, 10, 7, 0, 0, time.UTC), 2},
		{"0-30/10 9-17/4 * * MON-FRI", time.Date(2026, 9, 28, 10, 7, 0, 0, time.UTC), 2},
		{"0 0 * * 7l,0#1", time.Date(2026, 9, 28, 10, 7, 0, 0, time.UTC), 0},
		{"0 0 31 * 0#5", time.Date(2026, 9, 28, 10, 7, 0, 0, time.UTC), 0},
		{"60 * * * *", time.Date(2026, 9, 28, 10, 7, 0, 0, time.UTC), 0},
		{"* * L/2 * *", time.Date(2026, 9, 28, 10, 7, 0, 0, time.UTC), 0},
		{"* * * * L", time.Date(2026, 9, 28, 10, 7, 0, 0, time.UTC), 0},
		{"* * * * 1#0", time.Date(2026, 9, 28, 10, 7, 0, 0, time.UTC), 0},
		{"@reboot", time.Date(2026, 9, 28, 10, 7, 0, 0, time.UTC), 0},
	} {
		f.Add(tc.spec, tc.from.Unix(), tc.zone)
	}
	f.Fuzz(func(t *testing.T, spec string, unix int64, zone uint8) {
		s, err := cron.Parse(spec)
		r, ok := read(spec)
		if ok != (err == nil) {
			t.Fatalf("Parse: %q: Parse says %v, the doc's reading says %v", spec, err, ok)
		}
		if !ok {
			return
		}
		loc, err := time.LoadLocation(fuzzZones[int(zone)%len(fuzzZones)])
		if err != nil {
			t.Fatal(err)
		}
		// Anywhere in the four centuries from 1900, to the second.
		const first, span = -2208988800, 400 * 365 * 24 * 3600
		at := (unix-first)%span + first
		if at < first {
			at += span
		}
		from := time.Unix(at, 0).In(loc)
		limit := from.AddDate(0, 0, 40)
		next, want := s.Next(from), r.walk(from, limit)
		switch {
		case want.IsZero() && !next.IsZero() && next.Before(limit):
			t.Fatalf("Next: %q from %v: %v, which the walk does not name", spec, from, next)
		case !want.IsZero() && !next.Equal(want):
			t.Fatalf("Next: %q from %v: %v, the walk finds %v", spec, from, next, want)
		}
	})
}
