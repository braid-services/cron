package cron_test

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"braid.services/actor"
	"braid.services/cron"
	cronv1 "braid.services/cron/proto/braid/cron/v1"
	"braid.services/proc"
	"braid.services/proc/proctest"
)

type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.b.Write(p) }
func (l *logBuf) String() string              { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// at runs f in a synctest bubble whose clock reads start, with a node that
// logs to the returned buffer. Time passes as f sleeps.
func at(t *testing.T, start string, f func(t *testing.T, n *proc.Node, logs *logBuf)) {
	t.Helper()
	when, err := time.Parse(time.RFC3339, start)
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(time.Until(when))
		logs := &logBuf{}
		n, err := proc.NewNode(proc.Config{Admit: proc.AdmitAll, Name: "a", Resolver: proc.StaticResolver{}, Logger: slog.New(slog.NewTextHandler(logs, nil))})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = n.Stop(context.Background()) }()
		f(t, n, logs)
	})
}

// sleepUntil advances the bubble's clock to when, and lets every process
// settle.
func sleepUntil(t *testing.T, when string) {
	t.Helper()
	w, err := time.Parse(time.RFC3339, when)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(w))
	synctest.Wait()
}

// runs records the runs of the jobs whose Action it builds.
type runs struct {
	mu   sync.Mutex
	seen []cron.Run
}

func (r *runs) record(run cron.Run) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, run)
}

func (r *runs) action() cron.Action {
	return cron.Func(func(_ context.Context, run cron.Run) error { r.record(run); return nil })
}

// String lists the runs by when they were due, then by job: runs due
// together start together, in no particular order.
func (r *runs) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := slices.SortedFunc(slices.Values(r.seen), func(a, b cron.Run) int {
		return cmp.Or(a.Time.Compare(b.Time), strings.Compare(a.Job, b.Job))
	})
	out := make([]string, len(seen))
	for i, run := range seen {
		out[i] = run.Job + " " + run.Time.Format("15:04 MST")
	}
	return strings.Join(out, "; ")
}

// failures records OnFailure.
type failures struct {
	mu   sync.Mutex
	seen []string
}

func (f *failures) on(r cron.Run, reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, r.Time.Format("15:04")+" "+reason)
}

func (f *failures) String() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.seen, "; ")
}

// blocking is an Action that holds its run until the run is told to exit.
func blocking(started *runs) cron.Action {
	return cron.Func(func(ctx context.Context, r cron.Run) error {
		started.record(r)
		<-ctx.Done()
		return ctx.Err()
	})
}

// deaf is an Action that holds its run until the cron process tells it to
// exit, whatever its Deadline: it watches its process's context, which has
// none, where blocking's context ends at the Deadline by itself.
func deaf(started *runs) cron.Action {
	return func(p *proc.Process[proto.Message], r cron.Run) error {
		started.record(r)
		<-p.Context().Done()
		return context.Cause(p.Context())
	}
}

func inspect(t *testing.T, n *proc.Node, pid proc.PID) map[string]string {
	t.Helper()
	m, err := n.Inspect(t.Context(), pid)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func check(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s:\n got %s\nwant %s", what, got, want)
	}
}

func TestRunsOnSchedule(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		ny := zone(t, "America/New_York")
		r := &runs{}
		c, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{
			{Name: "quarter", Spec: "*/15 * * * *", Action: r.action()},
			{Name: "ny", Spec: "0 7 * * *", Location: ny, Action: r.action()},
			{Name: "every", Spec: "* * * * *", Action: r.action(), Disabled: true},
		}}, proc.WithName("cron"))
		if err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T11:00:30Z")
		check(t, "runs", r.String(), "quarter 10:15 UTC; quarter 10:30 UTC; quarter 10:45 UTC; ny 07:00 EDT; quarter 11:00 UTC")

		info := inspect(t, n, c.Addr().PID())
		check(t, "quarter", info["quarter"], "*/15 * * * * UTC, next 2026-09-28T11:15:00Z, last 2026-09-28T11:00:00Z")
		check(t, "ny", info["ny"], "0 7 * * * America/New_York, next 2026-09-29T07:00:00-04:00, last 2026-09-28T07:00:00-04:00")
		check(t, "every", info["every"], "* * * * * UTC, disabled")
		for _, p := range n.Processes() {
			if p.PID == c.Addr().PID() && p.Label != "cron" {
				t.Errorf("label %q", p.Label)
			}
		}
	})
}

// Guards I02.
func TestFirstRunIsTheMinuteAfterStart(t *testing.T) {
	at(t, "2026-09-28T10:07:00Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		r := &runs{}
		if _, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{{Name: "every", Spec: "* * * * *", Action: r.action()}}}); err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:09:59Z")
		check(t, "runs", r.String(), "every 10:08 UTC; every 10:09 UTC")
	})
}

func TestRunsAreProcesses(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		labels := make(chan string, 1)
		parents := make(chan proc.PID, 1)
		c, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{{Name: "report", Spec: "* * * * *", Action: func(p *proc.Process[proto.Message], r cron.Run) error {
			info, _ := p.Node().Process(p.PID())
			labels <- info.Label
			parents <- p.Parent()
			return nil
		}}}})
		if err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:08:30Z")
		check(t, "label", <-labels, "cron:report")
		if got := <-parents; got != c.Addr().PID() {
			t.Errorf("parent %v, want %v", got, c.Addr().PID())
		}
	})
}

func TestSendAndCall(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		got := make(chan string, 4)
		target, err := n.Spawn(func(p *proc.Process[*wrapperspb.StringValue]) error {
			for {
				m, err := p.Receive()
				if err != nil {
					return err
				}
				ctx, cancel := m.Context(context.Background())
				if d, ok := ctx.Deadline(); ok {
					got <- m.Body.GetValue() + " until " + d.UTC().Format("15:04:05")
				} else {
					got <- m.Body.GetValue()
				}
				cancel()
				if m.IsCall() {
					var err error
					if strings.HasPrefix(m.Body.GetValue(), "fail") {
						err = errors.New("refused")
					}
					_ = m.Reply(&emptypb.Empty{}, err)
				}
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		msg := func(prefix string) func(cron.Run) *wrapperspb.StringValue {
			return func(r cron.Run) *wrapperspb.StringValue {
				return wrapperspb.String(prefix + " " + r.Time.Format("15:04"))
			}
		}
		f := &failures{}
		_, err = cron.Start(n, cron.Spec{Jobs: []cron.Job{
			{Name: "send", Spec: "8 * * * *", Action: cron.Send(target, msg("sent"))},
			{Name: "call", Spec: "9 * * * *", Timeout: 30 * time.Second, Action: cron.Call(target, msg("called")), OnFailure: f.on},
			{Name: "fail", Spec: "10 * * * *", Action: cron.Call(target, msg("fail")), OnFailure: f.on},
		}})
		if err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:10:30Z")
		close(got)
		var all []string
		for s := range got {
			all = append(all, s)
		}
		check(t, "received", strings.Join(all, "; "), "sent 10:08; called 10:09 until 10:09:30; fail 10:10")
		check(t, "failures", f.String(), "10:10 refused")
	})
}

// Guards I08.
func TestFailures(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, logs *logBuf) {
		f := &failures{}
		flaky := 0
		c, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{
			{Name: "error", Spec: "* * * * *", OnFailure: f.on, Action: cron.Func(func(context.Context, cron.Run) error {
				flaky++
				if flaky == 1 {
					return errors.New("disk full")
				}
				return nil
			})},
			{Name: "panic", Spec: "8 * * * *", OnFailure: f.on, Action: cron.Func(func(context.Context, cron.Run) error { panic("kaboom") })},
			{Name: "quiet", Spec: "8 * * * *", Action: cron.Func(func(context.Context, cron.Run) error { return errors.New("unheard") })},
		}})
		if err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:08:30Z")
		got := f.String()
		if !strings.Contains(got, "10:08 disk full") || !strings.Contains(got, "10:08 panic: kaboom") {
			t.Errorf("failures %s", got)
		}
		info := inspect(t, n, c.Addr().PID())
		check(t, "error", info["error"], "* * * * * UTC, next 2026-09-28T10:09:00Z, last 2026-09-28T10:08:00Z, failed: disk full")
		check(t, "quiet", info["quiet"], "8 * * * * UTC, next 2026-09-28T11:08:00Z, last 2026-09-28T10:08:00Z, failed: unheard")
		if !strings.Contains(logs.String(), "unheard") {
			t.Errorf("a failure OnFailure does not hear is logged: %s", logs)
		}
		sleepUntil(t, "2026-09-28T10:09:30Z")
		check(t, "error, once it succeeds", inspect(t, n, c.Addr().PID())["error"], "* * * * * UTC, next 2026-09-28T10:10:00Z, last 2026-09-28T10:09:00Z")
	})
}

// Guards I05.
func TestOverlap(t *testing.T) {
	for _, tc := range []struct {
		overlap  cron.Overlap
		started  string
		running  string
		failures string
		skipped  int
	}{
		{cron.Allow, "job 10:08 UTC; job 10:09 UTC; job 10:10 UTC", "running 3", "", 0},
		{cron.Forbid, "job 10:08 UTC", "running 1", "", 2},
		{cron.Replace, "job 10:08 UTC; job 10:09 UTC; job 10:10 UTC", "running 1, failed: replaced", "10:08 replaced; 10:09 replaced", 0},
	} {
		t.Run(tc.overlap.String(), func(t *testing.T) {
			at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, logs *logBuf) {
				started, f := &runs{}, &failures{}
				c, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{{Name: "job", Spec: "* * * * *", Overlap: tc.overlap, Action: blocking(started), OnFailure: f.on}}})
				if err != nil {
					t.Fatal(err)
				}
				sleepUntil(t, "2026-09-28T10:10:30Z")
				check(t, "started", started.String(), tc.started)
				check(t, "failures", f.String(), tc.failures)
				check(t, "job", inspect(t, n, c.Addr().PID())["job"], "* * * * * UTC, next 2026-09-28T10:11:00Z, last 2026-09-28T10:10:00Z, "+tc.running)
				if got := strings.Count(logs.String(), "skipped a run"); got != tc.skipped {
					t.Errorf("logged %d skips, want %d: %s", got, tc.skipped, logs)
				}
			})
		})
	}
	check(t, "names", fmt.Sprint(cron.Allow, cron.Forbid, cron.Replace, cron.Overlap(7)), "allow forbid replace Overlap(7)")
}

// Guards I06.
func TestTimeout(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		started, f := &runs{}, &failures{}
		_, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{
			{Name: "slow", Spec: "* * * * *", Timeout: 10 * time.Second, Action: blocking(started), OnFailure: f.on},
			// Only the cron process's Exit ends this one, at its Deadline.
			{Name: "slower", Spec: "* * * * *", Timeout: 20 * time.Second, Action: deaf(started), OnFailure: f.on},
		}})
		if err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:08:09Z")
		check(t, "before the timeout", f.String(), "")
		sleepUntil(t, "2026-09-28T10:08:10Z")
		check(t, "at the timeout", f.String(), "10:08 timeout")
		sleepUntil(t, "2026-09-28T10:08:20Z")
		check(t, "then", f.String(), "10:08 timeout; 10:08 timeout")
	})
}

// A run's context ends at its Deadline. A run that ends by it, with
// context.DeadlineExceeded, times out as one told to exit then does; one
// whose DeadlineExceeded comes sooner, from a deadline of its own, fails
// with it.
func TestRunDeadline(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		f := &failures{}
		deadlines := make(chan string, 1)
		_, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{
			{Name: "sees", Spec: "8 * * * *", Timeout: 20 * time.Second, Action: cron.Func(func(ctx context.Context, r cron.Run) error {
				d, _ := ctx.Deadline()
				deadlines <- d.UTC().Format("15:04:05") + " " + r.Deadline.UTC().Format("15:04:05")
				return nil
			})},
			{Name: "ends by it", Spec: "9 * * * *", Timeout: 10 * time.Second, OnFailure: f.on, Action: func(_ *proc.Process[proto.Message], r cron.Run) error {
				time.Sleep(time.Until(r.Deadline))
				return context.DeadlineExceeded
			}},
			{Name: "its own", Spec: "10 * * * *", Timeout: 10 * time.Second, OnFailure: f.on, Action: func(*proc.Process[proto.Message], cron.Run) error {
				return context.DeadlineExceeded
			}},
			{Name: "no deadline", Spec: "11 * * * *", OnFailure: f.on, Action: func(*proc.Process[proto.Message], cron.Run) error {
				return context.DeadlineExceeded
			}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:11:30Z")
		check(t, "the context's deadline, and the run's", <-deadlines, "10:08:20 10:08:20")
		check(t, "failures", f.String(), "10:09 timeout; 10:10 context deadline exceeded; 10:11 context deadline exceeded")
	})
}

// A run that ends past its Deadline, before the cron process could tell it
// to exit, ends as it says; one that ends by its Deadline times out all the
// same.
// Guards I06.
func TestRunEndsPastItsDeadline(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		f := &failures{}
		_, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{
			{Name: "late", Spec: "8 * * * *", Timeout: 10 * time.Second, OnFailure: f.on, Action: func(*proc.Process[proto.Message], cron.Run) error {
				time.Sleep(15 * time.Second)
				return nil
			}},
			{Name: "by it", Spec: "8 * * * *", Timeout: 10 * time.Second, OnFailure: f.on, Action: func(_ *proc.Process[proto.Message], r cron.Run) error {
				time.Sleep(time.Until(r.Deadline))
				return context.DeadlineExceeded
			}},
			// Its OnFailure holds the cron process up from 10:08:05 to 10:08:20.
			{Name: "holds", Spec: "8 * * * *", OnFailure: func(cron.Run, string) { time.Sleep(15 * time.Second) }, Action: func(*proc.Process[proto.Message], cron.Run) error {
				time.Sleep(5 * time.Second)
				return errors.New("held")
			}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:08:30Z")
		check(t, "failures", f.String(), "10:08 timeout")
	})
}

// The cron process goes on while a run it told to exit takes its time, and
// does not tell it again.
// Guards I06.
func TestARunToldToExitMayTakeItsTime(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		f := &failures{}
		_, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{
			{Name: "lingers", Spec: "8 * * * *", Timeout: 10 * time.Second, OnFailure: f.on, Action: func(p *proc.Process[proto.Message], _ cron.Run) error {
				<-p.Context().Done()
				time.Sleep(5 * time.Second) // never, were the cron process to spin
				return nil
			}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:08:14Z")
		check(t, "told to exit", f.String(), "")
		sleepUntil(t, "2026-09-28T10:08:15Z")
		check(t, "ended", f.String(), "10:08 timeout")
	})
}

// Guards I02, I04.
func TestStartingDeadline(t *testing.T) {
	last := func(s string) *cronv1.State {
		w, _ := time.Parse(time.RFC3339, s)
		return &cronv1.State{LastRun: map[string]*timestamppb.Timestamp{
			"nightly": timestamppb.New(w), "tenth": timestamppb.New(w), "strict": timestamppb.New(w),
		}}
	}
	at(t, "2026-09-29T04:00:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		r := &runs{}
		var states []*cronv1.State
		_, err := cron.Start(n, cron.Spec{
			Jobs: []cron.Job{
				// Missed at 03:10, and still within two hours.
				{Name: "nightly", Spec: "10 3 * * *", StartingDeadline: 2 * time.Hour, Action: r.action()},
				// Missed seven times since its last run, 04:00 included, which
				// came before the process's first minute: runs once, for 04:00.
				{Name: "tenth", Spec: "*/10 * * * *", StartingDeadline: time.Hour, Action: r.action()},
				// Missed, and not caught up.
				{Name: "strict", Spec: "10 3 * * *", Action: r.action()},
				// Owed nothing from before it started.
				{Name: "fresh", Spec: "10 3 * * *", StartingDeadline: 2 * time.Hour, Action: r.action()},
			},
			Resume:  last("2026-09-29T02:50:00Z"),
			OnState: func(s *cronv1.State) { states = append(states, s) },
		})
		if err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-29T04:01:30Z")
		check(t, "caught up", r.String(), "nightly 03:10 UTC; tenth 04:00 UTC")
		if len(states) != 1 {
			t.Fatalf("%d states reported", len(states))
		}
		var got []string
		for name, ts := range states[0].GetLastRun() {
			got = append(got, name+" "+ts.AsTime().Format("15:04"))
		}
		slices.Sort(got)
		check(t, "state", strings.Join(got, "; "), "nightly 03:10; strict 02:50; tenth 04:00")
	})
	at(t, "2026-09-29T06:00:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		r := &runs{}
		_, err := cron.Start(n, cron.Spec{
			Jobs:   []cron.Job{{Name: "nightly", Spec: "10 3 * * *", StartingDeadline: 2 * time.Hour, Action: r.action()}},
			Resume: last("2026-09-28T03:10:00Z"),
		})
		if err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-29T06:01:30Z")
		check(t, "past the deadline", r.String(), "")
	})
}

// A cron process that takes over in the middle of a minute starts the run
// due in it that the one before did not: at once, not a minute later.
// Guards I02.
func TestResumeMidMinute(t *testing.T) {
	at(t, "2026-09-28T10:09:00.300Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		r := &runs{}
		last, _ := time.Parse(time.RFC3339, "2026-09-28T10:08:00Z")
		_, err := cron.Start(n, cron.Spec{
			Jobs: []cron.Job{
				{Name: "owed", Spec: "* * * * *", Action: r.action()},
				{Name: "fresh", Spec: "* * * * *", Action: r.action()},
			},
			Resume: &cronv1.State{LastRun: map[string]*timestamppb.Timestamp{"owed": timestamppb.New(last)}},
		})
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		check(t, "at once", r.String(), "owed 10:09 UTC")
		sleepUntil(t, "2026-09-28T10:10:30Z")
		check(t, "then", r.String(), "owed 10:09 UTC; fresh 10:10 UTC; owed 10:10 UTC")
	})
}

// Guards I11.
func TestControl(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, logs *logBuf) {
		ctx := t.Context()
		r := &runs{}
		c, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{{Name: "a", Spec: "* * * * *", Action: r.action()}}}, proc.WithName("cron"))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.AddJob(ctx, n, cron.Job{Name: "b", Spec: "* * * * *", Action: r.action()}); err != nil {
			t.Fatal(err)
		}
		if err := c.AddJob(ctx, n, cron.Job{Name: "a", Spec: "* * * * *", Action: r.action()}); !errors.Is(err, cron.ErrJobExists) {
			t.Errorf("AddJob of a taken name: %v", err)
		}
		if err := c.AddJob(ctx, n, cron.Job{Name: "c", Spec: "bad"}); err == nil {
			t.Error("AddJob of a bad job")
		}
		if err := c.AddJob(ctx, n, cron.Job{Name: "\xff", Spec: "@daily", Action: r.action()}); err == nil {
			t.Error("added a job whose name State cannot encode")
		}
		sleepUntil(t, "2026-09-28T10:08:30Z")
		check(t, "added", r.String(), "a 10:08 UTC; b 10:08 UTC")

		if err := c.DisableJob(ctx, n, "a"); err != nil {
			t.Fatal(err)
		}
		named := cron.Named("a", "cron")
		check(t, "a Crontab by name", named.String(), "{cron@a}")
		if err := named.RemoveJob(ctx, n, "b"); err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:10:30Z")
		check(t, "disabled and removed", r.String(), "a 10:08 UTC; b 10:08 UTC")
		if _, ok := inspect(t, n, c.Addr().PID())["b"]; ok {
			t.Error("a removed job is still inspected")
		}

		// Enabled, it runs from the next minute on, without catching up.
		if err := c.EnableJob(ctx, n, "a"); err != nil {
			t.Fatal(err)
		}
		if err := c.EnableJob(ctx, n, "a"); err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:11:30Z")
		check(t, "enabled", r.String(), "a 10:08 UTC; b 10:08 UTC; a 10:11 UTC")

		for name, err := range map[string]error{
			"remove":  c.RemoveJob(ctx, n, "nope"),
			"enable":  c.EnableJob(ctx, n, "nope"),
			"disable": c.DisableJob(ctx, n, "nope"),
		} {
			if !errors.Is(err, cron.ErrNoJob) {
				t.Errorf("%s of an unknown job: %v", name, err)
			}
		}
		if err := cron.Named("a", "nocron").RemoveJob(ctx, n, "a"); !errors.Is(err, proc.ErrNoProc) {
			t.Errorf("RemoveJob from no cron process: %v", err)
		}
		for what, op := range map[string]*cronv1.Control{
			"without an op":         {},
			"the job was withdrawn": {Op: &cronv1.Control_Add{Add: 1 << 60}},
		} {
			if _, err := c.Addr().Call[*emptypb.Empty](ctx, n, op); err == nil || !strings.Contains(err.Error(), what) {
				t.Errorf("%s: %v", what, err)
			}
		}
		// The Inspector's Call: an untyped call of a Control, from the node.
		if _, err := proc.AddrOf[proto.Message](c.Addr().PID()).Call[proto.Message](ctx, n, &cronv1.Control{Op: &cronv1.Control_Disable{Disable: "a"}}); err != nil {
			t.Errorf("an untyped Control: %v", err)
		}
		if !strings.Contains(inspect(t, n, c.Addr().PID())["a"], "disabled") {
			t.Error("an untyped Control did not disable the job")
		}
		if err := c.Addr().Send(ctx, n, &cronv1.Control{}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if !strings.Contains(logs.String(), "dropped a message sent without a call") {
			t.Errorf("a message sent without a call is not logged: %s", logs)
		}
	})
}

// A job enabled owes nothing from while it was disabled, its
// StartingDeadline notwithstanding.
// Guards I02.
func TestEnableOwesNothingMissed(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		r := &runs{}
		c, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{
			{Name: "hourly", Spec: "8 * * * *", StartingDeadline: time.Hour, Action: r.action()},
		}})
		if err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:08:30Z")
		if err := c.DisableJob(t.Context(), n, "hourly"); err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T11:10:30Z")
		if err := c.EnableJob(t.Context(), n, "hourly"); err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T11:11:30Z")
		check(t, "runs", r.String(), "hourly 10:08 UTC")
	})
}

// Guards I11.
func TestAddJobOnlyFromItsNode(t *testing.T) {
	c := proctest.New(t, "a", "b")
	if _, err := cron.Start(c.Node("a"), cron.Spec{}, proc.WithName("cron")); err != nil {
		t.Fatal(err)
	}
	remote := cron.Named("a", "cron")
	err := remote.AddJob(t.Context(), c.Node("b"), cron.Job{Name: "x", Spec: "@daily", Action: cron.Func(func(context.Context, cron.Run) error { return nil })})
	if err == nil || !strings.Contains(err.Error(), "only from the cron process's node") {
		t.Errorf("AddJob from another node: %v", err)
	}
	if err := remote.RemoveJob(t.Context(), c.Node("b"), "x"); !errors.Is(err, cron.ErrNoJob) {
		t.Errorf("RemoveJob from another node: %v", err)
	}
}

func TestInvalidSpecs(t *testing.T) {
	ok := cron.Func(func(context.Context, cron.Run) error { return nil })
	for want, spec := range map[string]cron.Spec{
		"cron: a job needs a valid UTF-8 Name":      {Jobs: []cron.Job{{Name: "\xff", Spec: "@daily", Action: ok}}},
		"cron: a job needs a Name":                  {Jobs: []cron.Job{{Spec: "@daily", Action: ok}}},
		`cron: job "x": "@often": unknown macro`:    {Jobs: []cron.Job{{Name: "x", Spec: "@often", Action: ok}}},
		`cron: job "x" has no Action`:               {Jobs: []cron.Job{{Name: "x", Spec: "@daily"}}},
		`cron: job "x": unknown Overlap(3)`:         {Jobs: []cron.Job{{Name: "x", Spec: "@daily", Action: ok, Overlap: 3}}},
		`cron: job "x": a negative Timeout`:         {Jobs: []cron.Job{{Name: "x", Spec: "@daily", Action: ok, Timeout: -1}}},
		`cron: job "x": a negative Timeout or Star`: {Jobs: []cron.Job{{Name: "x", Spec: "@daily", Action: ok, StartingDeadline: -1}}},
		`cron: two jobs named "x"`:                  {Jobs: []cron.Job{{Name: "x", Spec: "@daily", Action: ok}, {Name: "x", Spec: "@daily", Action: ok}}},
	} {
		if _, err := cron.Start(nil, spec); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("Start: %v, want %s", err, want)
		}
		if _, err := cron.Child("cron", spec); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("Child: %v, want %s", err, want)
		}
	}
}

// Guards I02, I09.
func TestChild(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		r := &runs{}
		resume := &cronv1.State{LastRun: map[string]*timestamppb.Timestamp{"every": timestamppb.New(time.Date(2026, 9, 28, 9, 0, 0, 0, time.UTC))}}
		child, err := cron.Child("cron", cron.Spec{
			Jobs:    []cron.Job{{Name: "every", Spec: "* * * * *", StartingDeadline: time.Hour, Action: r.action()}},
			Resume:  resume,
			OnState: func(st *cronv1.State) { st.LastRun["every"].Seconds -= 60 },
		})
		if err != nil {
			t.Fatal(err)
		}
		resume.LastRun["every"].Seconds = time.Now().Add(time.Hour).Unix()
		if _, err := actor.Supervise(n, actor.Spec{Children: []actor.ChildSpec{child}}); err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:08:30Z")
		first, _ := n.Whereis("cron")
		if err := n.Exit(t.Context(), first, "boom"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if again, _ := n.Whereis("cron"); again == first || again.IsZero() {
			t.Fatalf("not restarted: %v", again)
		}
		sleepUntil(t, "2026-09-28T10:09:30Z")
		check(t, "runs across the restart", r.String(), "every 10:07 UTC; every 10:08 UTC; every 10:09 UTC")
	})
}

// Guards I09.
func TestChildInstances(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		r := &runs{}
		opts := []proc.SpawnOption{proc.WithLabel("scheduled")}
		first, err := cron.Child("first", cron.Spec{Jobs: []cron.Job{
			{Name: "every", Spec: "* * * * *", Action: r.action()},
		}}, opts...)
		if err != nil {
			t.Fatal(err)
		}
		opts[0] = proc.WithLabel("changed")
		second := first
		second.Name = "second"
		if _, err := actor.Supervise(n, actor.Spec{Children: []actor.ChildSpec{first, second}}); err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:08:30Z")
		if err := cron.Named("a", "second").DisableJob(t.Context(), n, "every"); err != nil {
			t.Fatal(err)
		}
		a, _ := n.Whereis("first")
		b, _ := n.Whereis("second")
		info, _ := n.Process(a)
		check(t, "child label", info.Label, "scheduled")
		check(t, "first", inspect(t, n, a)["every"], "* * * * * UTC, next 2026-09-28T10:09:00Z, last 2026-09-28T10:08:00Z")
		check(t, "second", inspect(t, n, b)["every"], "* * * * * UTC, disabled, last 2026-09-28T10:08:00Z")
		sleepUntil(t, "2026-09-28T10:09:30Z")
		if err := n.Exit(t.Context(), b, "restart"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		check(t, "each resumes from its own state", r.String(), "every 10:08 UTC; every 10:08 UTC; every 10:09 UTC; every 10:09 UTC")
	})
}

// A job no date meets is never due, and holds nothing up.
func TestNeverDue(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		r := &runs{}
		c, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{
			{Name: "never", Spec: "0 0 30 2 *", StartingDeadline: time.Hour, Action: r.action()},
			{Name: "every", Spec: "* * * * *", Action: r.action()},
		}})
		if err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:09:30Z")
		check(t, "runs", r.String(), "every 10:08 UTC; every 10:09 UTC")
		check(t, "never", inspect(t, n, c.Addr().PID())["never"], "0 0 30 2 * UTC")
	})
}

// A run due while the node stops cannot start: it is a failure like any
// other.
// Guards I09.
func TestRunDueWhileTheNodeStops(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		hold := make(chan struct{})
		f := &failures{}
		var once sync.Once
		var states []string
		_, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{{
			Name: "job", Spec: "* * * * *",
			Action: cron.Func(func(context.Context, cron.Run) error { return errors.New("failed") }),
			OnFailure: func(r cron.Run, reason string) {
				f.on(r, reason)
				once.Do(func() { <-hold }) // the cron process is busy, past the next minute
			},
		}}, OnState: func(s *cronv1.State) {
			states = append(states, s.GetLastRun()["job"].AsTime().Format("15:04"))
		}})
		if err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:08:30Z")
		stopped := make(chan error)
		go func() { stopped <- n.Stop(context.Background()) }()
		sleepUntil(t, "2026-09-28T10:09:30Z")
		close(hold)
		if err := <-stopped; err != nil {
			t.Fatal(err)
		}
		check(t, "failures", f.String(), fmt.Sprintf("10:08 failed; 10:09 %v", proc.ErrNodeStopped))
		// The run that could not start is not reported come due: a successor
		// may start it late.
		check(t, "states", strings.Join(states, "; "), "10:08")
	})
}

// A StartingDeadline however long catches up, from however long ago, and
// runs on time.
// Guards I04.
func TestLongestStartingDeadline(t *testing.T) {
	at(t, "2026-09-28T10:09:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		r := &runs{}
		long := time.Duration(math.MaxInt64)
		yearAgo, _ := time.Parse(time.RFC3339, "2025-09-28T10:09:00Z")
		if _, err := cron.Start(n, cron.Spec{
			Jobs: []cron.Job{
				{Name: "every", Spec: "* * * * *", StartingDeadline: long, Action: r.action()},
				{Name: "hourly", Spec: "8 * * * *", StartingDeadline: long, Action: r.action()},
				{Name: "fresh", Spec: "* * * * *", StartingDeadline: long, Action: r.action()},
			},
			Resume: &cronv1.State{LastRun: map[string]*timestamppb.Timestamp{
				"every": timestamppb.New(yearAgo), "hourly": {},
			}},
		}); err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:10:30Z")
		check(t, "runs", r.String(), "hourly 10:08 UTC; every 10:09 UTC; every 10:10 UTC; fresh 10:10 UTC")
	})
}

// A StartingDeadline counts from the minute a run was due to the minute it
// starts in: a run a minute late starts within a minute, and not within
// any less.
// Guards I04.
func TestStartingDeadlineEdge(t *testing.T) {
	at(t, "2026-09-28T10:09:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		r := &runs{}
		last, _ := time.Parse(time.RFC3339, "2026-09-28T09:08:00Z")
		if _, err := cron.Start(n, cron.Spec{
			Jobs: []cron.Job{
				{Name: "minute", Spec: "8 * * * *", StartingDeadline: time.Minute, Action: r.action()},
				{Name: "less", Spec: "8 * * * *", StartingDeadline: time.Minute - time.Nanosecond, Action: r.action()},
			},
			Resume: &cronv1.State{LastRun: map[string]*timestamppb.Timestamp{
				"minute": timestamppb.New(last), "less": timestamppb.New(last),
			}},
		}); err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:10:30Z")
		check(t, "runs", r.String(), "minute 10:08 UTC")
	})
}

// Runs are linked to their cron process: they end when it does, with its
// reason.
// Guards I07.
func TestRunsEndWithTheCronProcess(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		started := &runs{}
		pids := make(chan proc.PID, 1)
		c, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{{Name: "job", Spec: "8 * * * *", Action: func(p *proc.Process[proto.Message], r cron.Run) error {
			pids <- p.PID()
			return deaf(started)(p, r)
		}}}})
		if err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:08:30Z")
		run := <-pids
		if err := n.Exit(t.Context(), c.Addr().PID(), "gone"); err != nil {
			t.Fatal(err)
		}
		reason, err := n.Wait(t.Context(), run)
		if err != nil {
			t.Fatal(err)
		}
		check(t, "the run's reason", reason, "gone")
	})
}

// A run Overlap Forbid skips is as good as run: State says it came due, so
// a successor does not start it.
// Guards I09.
func TestStateCountsASkippedRun(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		started := &runs{}
		var states []string
		_, err := cron.Start(n, cron.Spec{
			Jobs: []cron.Job{{Name: "job", Spec: "* * * * *", Overlap: cron.Forbid, Action: blocking(started)}},
			OnState: func(s *cronv1.State) {
				states = append(states, s.GetLastRun()["job"].AsTime().Format("15:04"))
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:09:30Z")
		check(t, "started", started.String(), "job 10:08 UTC")
		check(t, "states", strings.Join(states, "; "), "10:08; 10:09")
	})
}

// A removed job's runs are still bounded by their Timeout, and a job added
// again under its name counts them as its own: its Overlap sees them, and
// its OnFailure hears how they end.
// Guards I05.
func TestAJobAddedAgainHasItsRuns(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		started, f := &runs{}, &failures{}
		job := cron.Job{Name: "sync", Spec: "* * * * *", Overlap: cron.Forbid, Timeout: 150 * time.Second, Action: deaf(started), OnFailure: f.on}
		c, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{job}})
		if err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:08:30Z")
		if err := c.RemoveJob(t.Context(), n, "sync"); err != nil {
			t.Fatal(err)
		}
		if err := c.AddJob(t.Context(), n, job); err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:09:30Z")
		check(t, "Forbid sees the run of before", started.String(), "sync 10:08 UTC")
		check(t, "sync", inspect(t, n, c.Addr().PID())["sync"], "* * * * * UTC, next 2026-09-28T10:10:00Z, last 2026-09-28T10:09:00Z, running 1")
		sleepUntil(t, "2026-09-28T10:10:30Z")
		check(t, "its Timeout, told to the job added again", f.String(), "10:08 timeout")
		check(t, "then", started.String(), "sync 10:08 UTC")
		sleepUntil(t, "2026-09-28T10:11:30Z")
		check(t, "once it ended", started.String(), "sync 10:08 UTC; sync 10:11 UTC")
	})
}

// Forbid needs only one old run; Replace must end them all.
// Guards I05.
func TestOverlapWithSeveralRuns(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		started := &runs{}
		j := cron.Job{Name: "job", Spec: "* * * * *", Action: blocking(started)}
		c, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{
			j, {Name: "other", Spec: "8 10 * * *", Action: blocking(&runs{})},
		}})
		if err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:09:30Z")
		for _, policy := range []cron.Overlap{cron.Forbid, cron.Replace} {
			if err := c.RemoveJob(t.Context(), n, j.Name); err != nil {
				t.Fatal(err)
			}
			j.Overlap = policy
			if err := c.AddJob(t.Context(), n, j); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Minute)
			synctest.Wait()
		}
		check(t, "started", started.String(), "job 10:08 UTC; job 10:09 UTC; job 10:11 UTC")
		jobs := inspect(t, n, c.Addr().PID())
		check(t, "job", jobs["job"], "* * * * * UTC, next 2026-09-28T10:12:00Z, last 2026-09-28T10:11:00Z, running 1, failed: replaced")
		check(t, "other", jobs["other"], "8 10 * * * UTC, next 2026-09-29T10:08:00Z, last 2026-09-28T10:08:00Z, running 1")
	})
}

// A job removed while a run of it goes leaves the run going, until its
// Timeout, and its end is told to nobody.
// Guards I06.
func TestRemoveLeavesRunsGoing(t *testing.T) {
	at(t, "2026-09-28T10:07:30Z", func(t *testing.T, n *proc.Node, _ *logBuf) {
		started, f := &runs{}, &failures{}
		pids := make(chan proc.PID, 1)
		c, err := cron.Start(n, cron.Spec{Jobs: []cron.Job{{Name: "job", Spec: "8 * * * *", Timeout: 150 * time.Second, OnFailure: f.on, Action: func(p *proc.Process[proto.Message], r cron.Run) error {
			pids <- p.PID()
			return deaf(started)(p, r)
		}}}})
		if err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:08:30Z")
		run := <-pids
		if err := c.RemoveJob(t.Context(), n, "job"); err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:10:29Z")
		if _, ok := n.Process(run); !ok {
			t.Fatal("the run ended before its Timeout")
		}
		sleepUntil(t, "2026-09-28T10:10:30Z")
		if _, ok := n.Process(run); ok {
			t.Fatal("the run outlived its Timeout")
		}
		check(t, "failures", f.String(), "")
	})
}
