package cron_test

import (
	"sync/atomic"
	"testing"
	"time"

	"braid.services/cron"
	"braid.services/proc"
)

// clock is a wall clock a test steps, as an administrator or NTP does: the
// bubble's time goes on, and timers keep it, as the monotonic clock does.
type clock struct{ off atomic.Int64 }

func (c *clock) now() time.Time       { return time.Now().Round(0).Add(time.Duration(c.off.Load())) }
func (c *clock) step(d time.Duration) { c.off.Add(int64(d)) }

// A clock stepped back runs no minute twice: nothing runs until it is past
// the last minute checked again, not even a job added meanwhile.
// Guards I03.
func TestClockSteppedBack(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		clk, r := &clock{}, &runs{}
		c, err := cron.Start(n, cron.WithClock(cron.Spec{Jobs: []cron.Job{
			{Name: "every", Spec: "* * * * *", Action: r.action()},
		}}, clk.now))
		if err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:09:30Z")
		clk.step(-time.Hour)
		sleepUntil(t, "2026-09-28T10:10:30Z")
		if err := c.AddJob(t.Context(), n, cron.Job{Name: "added", Spec: "* * * * *", Action: r.action()}); err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T11:09:59Z") // 10:09:59 on the stepped clock
		check(t, "an hour later", r.String(), "every 10:08 UTC; every 10:09 UTC")
		check(t, "every", inspect(t, n, c.Addr().PID())["every"], "* * * * * UTC, next 2026-09-28T10:10:00Z, last 2026-09-28T10:09:00Z")
		sleepUntil(t, "2026-09-28T11:10:30Z")
		check(t, "once past it", r.String(), "every 10:08 UTC; every 10:09 UTC; added 10:10 UTC; every 10:10 UTC")
	})
}

// Guards I02, I03.
func TestActivationAfterClockStep(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		clk, r := &clock{}, &runs{}
		j := cron.Job{Name: "enabled", Disabled: true, Spec: "8,11 10 * * *", StartingDeadline: time.Hour, Action: r.action()}
		c, err := cron.Start(n, cron.WithClock(cron.Spec{Jobs: []cron.Job{j}}, clk.now))
		if err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:09:30Z")
		clk.step(-time.Hour)
		if err := c.EnableJob(t.Context(), n, j.Name); err != nil {
			t.Fatal(err)
		}
		j.Name, j.Disabled = "added", false
		if err := c.AddJob(t.Context(), n, j); err != nil {
			t.Fatal(err)
		}
		clk.step(time.Hour)
		sleepUntil(t, "2026-09-28T10:11:30Z")
		check(t, "nothing owed at 10:08", r.String(), "added 10:11 UTC; enabled 10:11 UTC")
	})
}

// A clock stepped back and put right runs on from where it is put right:
// the process reads it again within a minute.
// Guards I03.
func TestClockSteppedBackPutRight(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		clk, r := &clock{}, &runs{}
		if _, err := cron.Start(n, cron.WithClock(cron.Spec{Jobs: []cron.Job{
			{Name: "every", Spec: "* * * * *", Action: r.action()},
		}}, clk.now)); err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:09:30Z")
		clk.step(-time.Hour)
		sleepUntil(t, "2026-09-28T10:13:30Z")
		clk.step(time.Hour)
		sleepUntil(t, "2026-09-28T10:15:30Z")
		check(t, "runs", r.String(), "every 10:08 UTC; every 10:09 UTC; every 10:14 UTC; every 10:15 UTC")
	})
}

// A clock stepped forward skips the minutes between, as a cron process that
// was not running would: but for the latest run a job's StartingDeadline
// still allows.
// Guards I04.
func TestClockSteppedForward(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		clk, r := &clock{}, &runs{}
		_, err := cron.Start(n, cron.WithClock(cron.Spec{Jobs: []cron.Job{
			{Name: "every", Spec: "* * * * *", Action: r.action()},
			{Name: "deadline", Spec: "*/20 * * * *", StartingDeadline: 30 * time.Minute, Action: r.action()},
		}}, clk.now))
		if err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:08:30Z")
		clk.step(time.Hour)
		sleepUntil(t, "2026-09-28T10:09:30Z") // 11:09:30 on the stepped clock
		check(t, "runs", r.String(), "every 10:08 UTC; deadline 11:00 UTC; every 11:09 UTC")
	})
}

// A Timeout is time elapsed: a run is told to exit when it runs out,
// whichever way the wall clock stepped meanwhile.
// Guards I06.
func TestTimeoutAcrossClockSteps(t *testing.T) {
	for name, step := range map[string]time.Duration{"back": -time.Hour, "forward": time.Hour} {
		t.Run(name, func(t *testing.T) {
			at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
				clk, started, f := &clock{}, &runs{}, &failures{}
				_, err := cron.Start(n, cron.WithClock(cron.Spec{Jobs: []cron.Job{
					{Name: "slow", Spec: "8 10 * * *", Timeout: 10 * time.Minute, Action: deaf(started), OnFailure: f.on},
				}}, clk.now))
				if err != nil {
					t.Fatal(err)
				}
				sleepUntil(t, "2026-09-28T10:08:30Z")
				clk.step(step)
				sleepUntil(t, "2026-09-28T10:17:59Z")
				check(t, "before the timeout", f.String(), "")
				sleepUntil(t, "2026-09-28T10:18:00Z")
				check(t, "at the timeout", f.String(), "10:08 timeout")
			})
		})
	}
}

// Clocks that go back repeat a minute, which runs the first time only;
// clocks that go forward skip one, which does not run.
// Guards I01.
func TestClockChanges(t *testing.T) {
	t.Run("back", func(t *testing.T) {
		at(t, "2026-10-31T16:00:00Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
			r := &runs{}
			if _, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{
				{Name: "back", Spec: "30 1 * * *", Location: zone(t, "America/New_York"), Action: r.action()},
			}}); err != nil {
				t.Fatal(err)
			}
			sleepUntil(t, "2026-11-02T12:00:00Z")
			check(t, "November 1 and 2", r.String(), "back 01:30 EDT; back 01:30 EST")
		})
	})
	t.Run("gap ends at 03:45", func(t *testing.T) {
		at(t, "2026-09-26T12:15:00Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
			r := &runs{}
			loc := zone(t, "Pacific/Chatham")
			if _, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{
				{Name: "strict", Spec: "45 3 * * *", Location: loc, Action: r.action()},
				{Name: "late", Spec: "45 3 * * *", Location: loc, StartingDeadline: time.Hour, Action: r.action()},
			}}); err != nil {
				t.Fatal(err)
			}
			sleepUntil(t, "2026-09-26T14:00:00Z")
			check(t, "both on time", r.String(), "late 03:45 +1345; strict 03:45 +1345")
		})
	})
	t.Run("forward", func(t *testing.T) {
		at(t, "2027-03-13T12:00:00Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
			r := &runs{}
			if _, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{
				{Name: "forward", Spec: "30 2 * * *", Location: zone(t, "America/New_York"), Action: r.action()},
			}}); err != nil {
				t.Fatal(err)
			}
			sleepUntil(t, "2027-03-15T12:00:00Z")
			check(t, "March 15 only", r.String(), "forward 02:30 EDT")
		})
	})
}

// Guards I02.
func TestActivationInLocalMinute(t *testing.T) {
	at(t, "2026-09-28T10:07:50Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		r := &runs{}
		j := cron.Job{Name: "initial", Spec: "* * * * *", Location: time.FixedZone("LMT", 16), Action: r.action()}
		disabled := j
		disabled.Name, disabled.Disabled = "enabled", true
		c, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{j, disabled}})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.EnableJob(t.Context(), n, disabled.Name); err != nil {
			t.Fatal(err)
		}
		j.Name = "added"
		if err := c.AddJob(t.Context(), n, j); err != nil {
			t.Fatal(err)
		}
		jobs := inspect(t, n, c.Addr().PID())
		for _, name := range []string{"initial", "added", "enabled"} {
			check(t, name, jobs[name], "* * * * * LMT, next 2026-09-28T10:09:00+00:00")
		}
		sleepUntil(t, "2026-09-28T10:09:00Z")
		check(t, "activated at 10:08:06 LMT", r.String(), "added 10:09 LMT; enabled 10:09 LMT; initial 10:09 LMT")
	})
}

// A zone whose offset is not whole minutes starts its minutes apart from
// UTC's: each runs in the minute of the cron process that it starts in.
// Guards I04.
func TestZoneOffsetPartMinute(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		r := &runs{}
		lmt := time.FixedZone("LMT", 5*3600+41*60+16)
		if _, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{
			{Name: "every", Spec: "* * * * *", Location: lmt, Action: r.action()},
		}}); err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:09:30Z")
		check(t, "runs", r.String(), "every 15:49 LMT; every 15:50 LMT")
	})
}
