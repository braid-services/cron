package cron_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"braid.services/cron"
	cronv1 "braid.services/cron/proto/braid/cron/v1"
	"braid.services/proc"
	"braid.services/proc/proctest"
)

// states records what OnState is given of one job's last run.
type states struct {
	mu   sync.Mutex
	seen []string
}

func (s *states) on(job string) func(*cronv1.State) {
	return func(st *cronv1.State) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.seen = append(s.seen, st.GetLastRun()[job].AsTime().Format("15:04:05"))
	}
}

func (s *states) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.seen, "; ")
}

// A run started by RunJob is under its job's Overlap, whether the previous
// one was started so or by the schedule, and the schedule's next is under it
// as well. RunJob returns while the run goes.
// Guards I12.
func TestRunJob(t *testing.T) {
	for _, tc := range []struct {
		overlap  cron.Overlap
		second   error  // RunJob's while a run goes
		last     string // the job's, after it
		started  string
		running  string
		failures string
		states   string
	}{
		{cron.Allow, nil, "10:08", "job 10:07 UTC; job 10:08 UTC; job 10:10 UTC; job 10:10 UTC", "running 4", "", "10:07:00; 10:08:00; 10:10:00; 10:10:00"},
		{cron.Forbid, cron.ErrRunning, "10:07", "job 10:07 UTC", "running 1", "", "10:07:00; 10:10:00"},
		{cron.Replace, nil, "10:08", "job 10:07 UTC; job 10:08 UTC; job 10:10 UTC; job 10:10 UTC", "running 1, failed: replaced", "10:07 replaced; 10:08 replaced; 10:10 replaced", "10:07:00; 10:08:00; 10:10:00; 10:10:00"},
	} {
		t.Run(tc.overlap.String(), func(t *testing.T) {
			at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
				started, f, st := &runs{}, &failures{}, &states{}
				c, err := cron.Start(n, cron.Spec{
					Jobs:    []cron.Job{{Name: "job", Spec: "*/10 * * * *", Overlap: tc.overlap, Action: deaf(started), OnFailure: f.on}},
					OnState: st.on("job"),
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := c.RunJob(t.Context(), n, "job"); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				check(t, "at once", started.String(), "job 10:07 UTC")
				check(t, "the job then", inspect(t, n, c.Addr().PID())["job"], "*/10 * * * * UTC, next 2026-09-28T10:10:00Z, last 2026-09-28T10:07:00Z, running 1")
				sleepUntil(t, "2026-09-28T10:08:30Z")
				if err := c.RunJob(t.Context(), n, "job"); !errors.Is(err, tc.second) {
					t.Fatalf("beside the first: %v, want %v", err, tc.second)
				}
				if job := inspect(t, n, c.Addr().PID())["job"]; !strings.Contains(job, "last 2026-09-28T"+tc.last) {
					t.Errorf("after that, %s; want last %s", job, tc.last)
				}
				sleepUntil(t, "2026-09-28T10:10:30Z") // the schedule's
				if err := c.RunJob(t.Context(), n, "job"); !errors.Is(err, tc.second) {
					t.Fatalf("beside the schedule's: %v, want %v", err, tc.second)
				}
				synctest.Wait()
				check(t, "started", started.String(), tc.started)
				check(t, "failures", f.String(), tc.failures)
				check(t, "states", st.String(), tc.states)
				check(t, "job", inspect(t, n, c.Addr().PID())["job"], "*/10 * * * * UTC, next 2026-09-28T10:20:00Z, last 2026-09-28T10:10:00Z, "+tc.running)
			})
		})
	}
}

// A run started by RunJob has its job's Timeout from when it starts.
// Guards I12.
func TestRunJobTimeout(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		started, f := &runs{}, &failures{}
		c, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{
			{Name: "slow", Spec: "@daily", Overlap: cron.Forbid, Timeout: 10 * time.Second, Action: deaf(started), OnFailure: f.on},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.RunJob(t.Context(), n, "slow"); err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:07:39Z")
		check(t, "before the timeout", f.String(), "")
		sleepUntil(t, "2026-09-28T10:07:40Z")
		check(t, "at the timeout", f.String(), "10:07 timeout")
		if err := c.RunJob(t.Context(), n, "slow"); err != nil {
			t.Fatalf("once it ended: %v", err)
		}
	})
}

// A disabled job runs when asked to, and stays disabled; one there is not,
// or no more, does not.
// Guards I12.
func TestRunJobDisabledOrGone(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		r, st := &runs{}, &states{}
		c, err := cron.Start(n, cron.Spec{
			Jobs:    []cron.Job{{Name: "job", Spec: "* * * * *", Disabled: true, Action: r.action()}},
			OnState: st.on("job"),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.RunJob(t.Context(), n, "job"); err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:09:30Z")
		check(t, "disabled", r.String(), "job 10:07 UTC")
		check(t, "job", inspect(t, n, c.Addr().PID())["job"], "* * * * * UTC, disabled, last 2026-09-28T10:07:00Z")
		if err := c.RemoveJob(t.Context(), n, "job"); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"job", "nope", ""} {
			if err := c.RunJob(t.Context(), n, name); !errors.Is(err, cron.ErrNoJob) {
				t.Errorf("RunJob of %q: %v", name, err)
			}
		}
		check(t, "states", st.String(), "10:07:00")
	})
}

// RunJob's run is that of the minute it starts in, on the job's clock: one of
// the schedule yet to start in it does not, and one that has started has the
// same Time.
// Guards I12.
func TestRunJobIsTheMinutesRun(t *testing.T) {
	at(t, "2026-09-28T10:07:50Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		r, st := &runs{}, &states{}
		c, err := cron.Start(n, cron.Spec{
			// Its minutes start at the 44th second of UTC's: 10:08 has begun,
			// and its run of the schedule starts at 10:08:00 UTC.
			Jobs:    []cron.Job{{Name: "job", Spec: "* * * * *", Location: time.FixedZone("LMT", 16), Action: r.action()}},
			OnState: st.on("job"),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.RunJob(t.Context(), n, "job"); err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:08:30Z")
		check(t, "not beside it", r.String(), "job 10:08 LMT")
		sleepUntil(t, "2026-09-28T10:09:10Z")
		if err := c.RunJob(t.Context(), n, "job"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		check(t, "after it", r.String(), "job 10:08 LMT; job 10:09 LMT; job 10:09 LMT")
		check(t, "states", st.String(), "10:07:44; 10:08:44; 10:08:44")
	})
}

// With its clock stepped back, or behind the one its State names a run by, a
// cron process does not run a job in a minute before its last, or before it
// was activated: the State never goes back.
// Guards I12.
func TestRunJobAfterClockStep(t *testing.T) {
	at(t, "2026-09-28T10:07:50Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		clk := &clock{}
		r, st := &runs{}, &states{}
		last := timestamppb.New(time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC))
		c, err := cron.Start(n, cron.WithClock(cron.Spec{
			Jobs: []cron.Job{
				{Name: "part", Spec: "@daily", Location: time.FixedZone("LMT", 16), Action: r.action()},
				{Name: "never ran", Spec: "@daily", Action: r.action()},
				{Name: "ahead", Spec: "@daily", Action: r.action()},
			},
			Resume:  &cronv1.State{LastRun: map[string]*timestamppb.Timestamp{"ahead": last}},
			OnState: st.on("part"),
		}, clk.now))
		if err != nil {
			t.Fatal(err)
		}
		run := func(name string) {
			t.Helper()
			if err := c.RunJob(t.Context(), n, name); err != nil {
				t.Fatal(err)
			}
		}
		run("part")
		clk.step(-time.Hour)
		run("part")
		run("never ran")
		run("ahead")
		synctest.Wait()
		check(t, "runs", r.String(), "never ran 10:07 UTC; part 10:08 LMT; part 10:08 LMT; ahead 12:00 UTC")
		check(t, "states", st.String(), "10:07:44; 10:07:44; 10:07:44; 10:07:44")
	})
}

// A run that cannot start is an error to who asked for it, and not a run:
// neither the State nor OnFailure hears of it.
// Guards I12.
func TestRunJobWhileTheNodeStops(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		r, f, st := &runs{}, &failures{}, &states{}
		hold := make(chan struct{})
		var held atomic.Bool
		c, err := cron.Start(n, cron.WithClock(cron.Spec{
			Jobs:    []cron.Job{{Name: "job", Spec: "@daily", Action: r.action(), OnFailure: f.on}},
			OnState: st.on("job"),
		}, func() time.Time {
			if held.CompareAndSwap(true, false) {
				<-hold
			}
			return time.Now()
		}))
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		held.Store(true) // the clock is read next as the call is taken
		asked := make(chan error)
		go func() { asked <- c.RunJob(context.Background(), n, "job") }()
		synctest.Wait()
		stopped := make(chan error)
		go func() { stopped <- n.Stop(context.Background()) }()
		synctest.Wait()
		close(hold)
		if err := <-asked; !errors.Is(err, proc.ErrNodeStopped) {
			t.Errorf("RunJob: %v", err)
		}
		if err := <-stopped; err != nil {
			t.Fatal(err)
		}
		check(t, "runs", r.String(), "")
		check(t, "failures", f.String(), "")
		check(t, "states", st.String(), "")
	})
}

// Any node may ask for a run, and is told why there is none.
// Guards I12.
func TestRunJobFromAnotherNode(t *testing.T) {
	inBubble(t, "2026-09-28T10:07:30Z", func(t *testing.T) {
		c := proctest.New(t, "a", "b")
		started := &runs{}
		if _, err := cron.Start(c.Node("a"), cron.Spec{Jobs: []cron.Job{
			{Name: "sync", Spec: "@daily", Overlap: cron.Forbid, Action: blocking(started)},
		}}, proc.WithName("cron")); err != nil {
			t.Fatal(err)
		}
		tab := cron.Named("a", "cron")
		for _, ask := range []struct {
			job  string
			want error
		}{{"sync", nil}, {"sync", cron.ErrRunning}, {"nope", cron.ErrNoJob}} {
			if err := tab.RunJob(t.Context(), c.Node("b"), ask.job); !errors.Is(err, ask.want) {
				t.Errorf("RunJob of %s from b: %v, want %v", ask.job, err, ask.want)
			}
		}
		synctest.Wait()
		check(t, "started", started.String(), "sync 10:07 UTC")
	})
}

// A clock that jumped ahead and was put right leaves minutes checked that are
// yet to come. A run asked for then is of the minute it is, and the jobs of a
// successor go on from there.
// Guards I12.
func TestRunJobAfterClockJump(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		clk := &clock{}
		r, st := &runs{}, &states{}
		var last *cronv1.State
		on := st.on("job")
		spec := cron.Spec{
			Jobs:    []cron.Job{{Name: "job", Spec: "*/10 * * * *", Action: r.action()}},
			OnState: func(s *cronv1.State) { last = s; on(s) },
		}
		c, err := cron.Start(n, cron.WithClock(spec, clk.now))
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait() // the job is activated before the jump
		clk.step(5 * time.Hour)
		sleepUntil(t, "2026-09-28T10:08:30Z") // 15:08 is checked
		clk.step(-5 * time.Hour)
		for _, when := range []string{"2026-09-28T10:08:40Z", "2026-09-28T10:09:10Z"} {
			sleepUntil(t, when)
			if err := c.RunJob(t.Context(), n, "job"); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		check(t, "runs", r.String(), "job 10:08 UTC; job 10:09 UTC")
		check(t, "states", st.String(), "10:08:00; 10:09:00")

		if err := n.Exit(t.Context(), c.Addr().PID(), "restart"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		spec.Resume = last
		if _, err := cron.Start(n, cron.WithClock(spec, clk.now)); err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:20:30Z")
		check(t, "resumed", r.String(), "job 10:08 UTC; job 10:09 UTC; job 10:10 UTC; job 10:20 UTC")
	})
}

// A run missed that its job still owes, as when the clock stepped forward or
// the host was suspended, starts before one asked for, which would take its
// place: beside it, in its place or not at all, by the job's Overlap.
// Guards I12.
func TestRunJobStartsWhatIsOwedFirst(t *testing.T) {
	for _, tc := range []struct {
		overlap  cron.Overlap
		want     error
		started  string
		failures string
		states   string
	}{
		{cron.Allow, nil, "job 11:00 UTC; job 11:07 UTC", "", "11:00:00; 11:07:00"},
		{cron.Forbid, cron.ErrRunning, "job 11:00 UTC", "", "11:00:00"},
		{cron.Replace, nil, "job 11:00 UTC; job 11:07 UTC", "11:00 replaced", "11:00:00; 11:07:00"},
	} {
		t.Run(tc.overlap.String(), func(t *testing.T) {
			at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
				clk := &clock{}
				started, f, st := &runs{}, &failures{}, &states{}
				c, err := cron.Start(n, cron.WithClock(cron.Spec{
					Jobs: []cron.Job{{
						Name: "job", Spec: "0 * * * *", StartingDeadline: 30 * time.Minute, Overlap: tc.overlap,
						Action: deaf(started), OnFailure: f.on,
					}},
					OnState: st.on("job"),
				}, clk.now))
				if err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				clk.step(time.Hour) // the process has yet to read it
				if err := c.RunJob(t.Context(), n, "job"); !errors.Is(err, tc.want) {
					t.Errorf("RunJob: %v, want %v", err, tc.want)
				}
				synctest.Wait()
				check(t, "started", started.String(), tc.started)
				check(t, "failures", f.String(), tc.failures)
				check(t, "states", st.String(), tc.states)
			})
		})
	}
}

// A run asked for in a minute the process has yet to check stands for the
// schedule's of that minute, and for those missed before: one run starts, for
// any Overlap. The process checks its other jobs next.
// Guards I12.
func TestRunJobStandsForTheMinutesRun(t *testing.T) {
	for _, overlap := range []cron.Overlap{cron.Allow, cron.Forbid, cron.Replace} {
		t.Run(overlap.String(), func(t *testing.T) {
			at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
				clk := &clock{}
				r, f, st := &runs{}, &failures{}, &states{}
				c, err := cron.Start(n, cron.WithClock(cron.Spec{
					Jobs: []cron.Job{
						{Name: "job", Spec: "* * * * *", StartingDeadline: time.Hour, Overlap: overlap, Action: r.action(), OnFailure: f.on},
						{Name: "other", Spec: "* * * * *", Action: r.action()},
					},
					OnState: st.on("job"),
				}, clk.now))
				if err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				clk.step(3 * time.Minute) // the process has yet to read it
				if err := c.RunJob(t.Context(), n, "job"); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				check(t, "runs", r.String(), "job 10:10 UTC; other 10:10 UTC")
				check(t, "failures", f.String(), "")
				check(t, "states", st.String(), "10:10:00; 10:10:00")
				sleepUntil(t, "2026-09-28T10:08:30Z") // 10:11:30 on the stepped clock
				check(t, "then", r.String(), "job 10:10 UTC; other 10:10 UTC; job 10:11 UTC; other 10:11 UTC")
			})
		})
	}
}

// A disabled job owes nothing: RunJob starts the run asked for alone. Nor
// does it start one of a minute checked before the clock stepped back.
// Guards I03, I12.
func TestRunJobStartsNothingNotOwed(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		clk := &clock{}
		r := &runs{}
		job := cron.Job{Name: "checked", Spec: "0 * * * *", StartingDeadline: 30 * time.Minute, Action: r.action()}
		disabled := job
		disabled.Name, disabled.Disabled = "disabled", true
		c, err := cron.Start(n, cron.WithClock(cron.Spec{Jobs: []cron.Job{job, disabled}}, clk.now))
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		clk.step(3*time.Hour + 10*time.Minute) // 13:17:30, which the process has yet to read
		if err := c.RunJob(t.Context(), n, "disabled"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		check(t, "disabled", r.String(), "checked 13:00 UTC; disabled 13:17 UTC")
		clk.step(5*time.Hour + 30*time.Minute)  // 18:47:30
		sleepUntil(t, "2026-09-28T10:08:30Z")   // 18:48 is checked, too late for 18:00
		clk.step(-3*time.Hour - 30*time.Minute) // 15:18:30
		if err := c.RunJob(t.Context(), n, "checked"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		check(t, "checked", r.String(), "checked 13:00 UTC; disabled 13:17 UTC; checked 15:18 UTC")
	})
}

// A run asked for on a clock stepped back behind its job's activation is of
// the minute the job was activated in: a successor resumed from the State owes
// none from before, whether the job is new or was removed and added again.
// Guards I02, I12.
func TestRunJobNotBeforeActivation(t *testing.T) {
	for name, tc := range map[string]struct {
		spec    string
		readd   bool
		started string
	}{
		"new":         {"0 * * * *", false, "job 10:09 UTC"},
		"added again": {"8 * * * *", true, "job 10:08 UTC; job 10:09 UTC"},
	} {
		t.Run(name, func(t *testing.T) {
			start := "2026-09-28T10:09:30Z"
			if tc.readd {
				start = "2026-09-28T10:07:30Z"
			}
			at(t, start, func(t *testing.T, n *proc.Node, _ *logBuf) {
				clk := &clock{}
				r := &runs{}
				var last *cronv1.State
				job := cron.Job{Name: "job", Spec: tc.spec, StartingDeadline: 2 * time.Hour, Action: r.action()}
				spec := cron.Spec{Jobs: []cron.Job{job}, OnState: func(s *cronv1.State) { last = s }}
				c, err := cron.Start(n, cron.WithClock(spec, clk.now))
				if err != nil {
					t.Fatal(err)
				}
				sleepUntil(t, "2026-09-28T10:09:40Z")
				clk.step(-time.Hour)
				if tc.readd {
					if err := c.RemoveJob(t.Context(), n, "job"); err != nil {
						t.Fatal(err)
					}
					if err := c.AddJob(t.Context(), n, job); err != nil {
						t.Fatal(err)
					}
				}
				if err := c.RunJob(t.Context(), n, "job"); err != nil {
					t.Fatal(err)
				}
				clk.step(time.Hour)
				sleepUntil(t, "2026-09-28T10:12:30Z")
				if err := n.Exit(t.Context(), c.Addr().PID(), "restart"); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				spec.Resume = last
				if _, err := cron.Start(n, cron.WithClock(spec, clk.now)); err != nil {
					t.Fatal(err)
				}
				sleepUntil(t, "2026-09-28T10:14:30Z")
				check(t, "runs", r.String(), tc.started)
			})
		})
	}
}
