package cron_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/protobuf/proto"

	"braid.services/cron"
	cronv1 "braid.services/cron/proto/braid/cron/v1"
	"braid.services/proc"
)

// FuzzCron reads bytes as operations on a cron process in a synctest
// bubble: time passing, the wall clock stepped back or forward, runs that
// succeed, fail, panic or hang, jobs run by RunJob, disabled, enabled,
// removed and added again, and the process restarted from the last State it
// reported. A
// reckoning of the process, worked out from each job's Schedule alone, says
// when it wakes, which run each minute owes, and how each run ends; the
// checker compares every run started, every end of a run that hangs, what
// OnFailure heard and what OnState reported, at the time each happened,
// and fails with the promise first broken: Runs, Ends, OnFailure, State or
// Control.
// Guards I02, I03, I04, I05, I06, I07, I08, I09, I11, I12.
func FuzzCron(f *testing.F) {
	for _, seed := range [][]byte{
		{},
		{1, 20},                                  // 21 minutes
		{3, 12, 1, 12, 3, 0, 1, 12},              // every hangs, then succeeds
		{3, 13, 1, 30},                           // five hangs: Forbid skips
		{3, 14, 1, 10},                           // two hangs: Replace
		{3, 5, 3, 10, 1, 40},                     // five fails, two panics
		{1, 3, 2, 48, 1, 5, 2, 32, 1, 70},        // an hour back, then put right
		{4, 1, 1, 3, 2, 48, 5, 1, 2, 32, 1, 1},   // five enabled after a step back
		{6, 2, 0, 19, 6, 2},                      // two added after its local minute began
		{1, 3, 2, 32, 1, 3},                      // an hour forward
		{1, 3, 4, 1, 1, 5, 5, 1, 1, 7},           // five disabled, then enabled between its minutes
		{3, 12, 1, 0, 6, 0, 1, 4},                // a hanging run outlives its job, to its Timeout
		{1, 59, 2, 32, 2, 15, 2, 12, 2, 0, 1, 0}, // hourly's run 30 minutes late, at its deadline
		{1, 59, 2, 32, 2, 15, 2, 13, 2, 0, 1, 0}, // and 31, past it
		{1, 3, 2, 48, 6, 0, 6, 0, 1, 30},         // an hour back, every removed and added again
		{1, 3, 6, 0, 1, 2, 6, 0, 1, 3},           // every removed, then added again
		{3, 12, 1, 3, 6, 0, 6, 0, 1, 4},          // a hanging run outlives its job, which comes back at once
		{1, 8, 7, 0, 1, 40},                      // a restart resumes
		{3, 13, 1, 6, 7, 0, 2, 33, 7, 0},         // a restart after two hours forward
		{1, 30, 2, 48, 0, 30, 7, 0, 1, 20},       // an hour back, a restart behind
		{8, 0, 1, 3, 8, 0, 8, 0, 1, 3},           // every run by RunJob, once and twice at once
		{3, 13, 8, 1, 0, 60, 8, 1, 1, 12},        // five run so hangs: Forbid refuses another, and skips
		{3, 14, 8, 2, 0, 5, 8, 2, 1, 4},          // two run so hangs: Replace
		{4, 0, 8, 0, 1, 3, 5, 0, 1, 2},           // every run while disabled, then enabled
		{6, 3, 8, 3, 6, 3, 8, 3, 1, 1},           // hourly run once removed, and once added again
		{0, 19, 8, 2, 1, 4},                      // two run in the local minute its next is due in
		{0, 19, 8, 2, 2, 48, 8, 2, 8, 0, 7, 0},   // two and every run after an hour back, then a restart
		{1, 59, 2, 32, 2, 15, 2, 12, 8, 3, 1, 1}, // hourly run as its late one is owed
		{7, 0, 8, 1, 3, 13, 8, 1, 7, 0, 8, 1},    // five run in each incarnation, one ended by a restart
		{2, 32, 1, 0, 2, 48, 8, 3, 7, 0, 1, 70},  // hourly run once an hour's jump is put right, then a restart
		{1, 3, 2, 14, 8, 1, 8, 2, 8, 0, 1, 3},    // five, two and every run before their late ones started
		{3, 13, 1, 3, 2, 14, 8, 1, 1, 3},         // five run as its late one hangs: Forbid refuses it
		{2, 2, 8, 2, 3, 6, 2, 2, 8, 2},           // two run as its late one starts and ends: Replace, or not
		{2, 48, 8, 3, 2, 32, 7, 0, 1, 3},         // hourly run an hour before it was added, then a restart
		{4, 3, 2, 32, 2, 3, 8, 3, 5, 3, 1, 1},    // hourly run while disabled, its late one not owed
		// hourly run on a clock 10 hours back, 17 minutes past one of its minutes
		{1, 60, 2, 47, 2, 14, 2, 14, 1, 0, 2, 57, 2, 30, 8, 3, 1, 1},
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, ops []byte) {
		synctest.Test(t, func(t *testing.T) { newCronWorld(t).run(ops) })
	})
}

// The jobs of FuzzCron's cron processes: every Overlap, with and without a
// Timeout and a StartingDeadline. A Timeout's fraction of a second keeps a
// run's end off the instants minutes start and operations come.
var fuzzJobs = []struct {
	name     string
	spec     string
	overlap  cron.Overlap
	timeout  time.Duration
	deadline time.Duration
	loc      *time.Location
}{
	{"every", "* * * * *", cron.Allow, 150*time.Second + 123456789, 0, time.UTC},
	{"five", "*/5 * * * *", cron.Forbid, 390*time.Second + 123456789, 15 * time.Minute, time.UTC},
	{"two", "*/2 * * * *", cron.Replace, 0, 0, time.FixedZone("LMT", 16)},
	{"hourly", "7 * * * *", cron.Allow, 90*time.Second + 123456789, 30 * time.Minute, time.UTC},
}

// What a job's runs do.
const (
	modeOK = iota
	modeFail
	modePanic
	modeHang
)

// The operations, an input's even bytes modulo opCount.
const (
	opSeconds = iota
	opMinutes
	opStep
	opMode
	opDisable
	opEnable
	opRemoveOrAdd
	opRestart
	opRun
	opCount
)

// event is what the cron process did, or the reckoning says it does, at a
// time.
type event struct {
	at   time.Duration // since the bubble's start
	what string
}

func (e event) String() string { return fmt.Sprintf("%v %s", e.at, e.what) }

// cronWorld is the cron process FuzzCron drives, what it saw it do, and the
// reckoning of what it does.
type cronWorld struct {
	t      *testing.T
	n      *proc.Node
	clk    *clock
	scheds []*cron.Schedule
	modes  [4]atomic.Int32
	tab    cron.Crontab
	inc    int
	broken []string

	mu     sync.Mutex
	seen   []event
	resume *cronv1.State // the last State reported, for a restart

	m reckoning
}

// reckoning is the cron process as its Schedules say it behaves.
type reckoning struct {
	jobs    []*mjob // in the process's order
	runs    []*mrun // the runs whose ends it has not heard of
	checked time.Time
	wake    time.Time // when its loop goes round next, by the bubble's clock
	resume  map[string]time.Time
	want    []event
}

type mjob struct {
	i           int
	since, last time.Time
	disabled    bool
}

type mrun struct {
	i        int
	due      time.Time
	deadline time.Time // when it is told to exit; zero for none, or once told
	hang     bool
	ending   string // why it ends, once it does
}

func newCronWorld(t *testing.T) *cronWorld {
	time.Sleep(time.Until(fuzzStart))
	n, err := proc.NewNode(proc.Config{Admit: proc.AdmitAll, Name: "a", Resolver: proc.StaticResolver{}, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Stop(context.Background()) })
	w := &cronWorld{t: t, n: n, clk: &clock{}}
	for _, j := range fuzzJobs {
		s, err := cron.Parse(j.spec)
		if err != nil {
			t.Fatal(err)
		}
		w.scheds = append(w.scheds, s)
	}
	return w
}

func (w *cronWorld) run(ops []byte) {
	w.start()
	ops = ops[:min(len(ops), 128)]
	for ; len(ops) >= 2; ops = ops[2:] {
		w.do(ops[0], ops[1])
	}
	w.sleep(10 * time.Minute)
	w.check()
}

func (w *cronWorld) do(op, arg byte) {
	switch op % opCount {
	case opSeconds:
		w.sleep(time.Duration(1+int(arg)) * time.Second)
	case opMinutes:
		w.sleep(time.Duration(1+int(arg)%90) * time.Minute)
	case opStep:
		d := time.Duration(1+int(arg%16)) * time.Minute
		if arg&32 != 0 {
			d *= 60
		}
		if arg&16 != 0 {
			d = -d
		}
		w.clk.step(d)
	case opMode:
		w.modes[arg%4].Store(int32(arg / 4 % 4))
	case opDisable, opEnable, opRemoveOrAdd:
		w.control(op%opCount, int(arg%4))
	case opRestart:
		w.restart()
	case opRun:
		w.runJob(int(arg % 4))
	}
}

// sleep lets d pass, and a millisecond more, so that no operation comes at
// an instant the process does something at.
func (w *cronWorld) sleep(d time.Duration) {
	end := time.Now().Add(d + time.Millisecond)
	for !w.m.wake.After(end) {
		w.iterate(w.m.wake)
	}
	time.Sleep(time.Until(end))
	synctest.Wait()
}

// job is fuzzJobs[i] for a cron process of incarnation inc.
func (w *cronWorld) job(i, inc int) cron.Job {
	j := fuzzJobs[i]
	return cron.Job{
		Name: j.name, Spec: j.spec, Location: j.loc, Overlap: j.overlap, Timeout: j.timeout, StartingDeadline: j.deadline,
		Action: func(p *proc.Process[proto.Message], r cron.Run) error {
			w.record("start %s %s %d", r.Job, r.Time.UTC().Format(time.DateTime), inc)
			switch w.modes[i].Load() {
			case modeFail:
				return errors.New("failed")
			case modePanic:
				panic("boom")
			case modeHang:
				<-p.Context().Done()
				reason := "?"
				if e, ok := errors.AsType[*proc.ExitError](context.Cause(p.Context())); ok {
					reason = e.Reason
				}
				w.record("end %s %s %s", r.Job, r.Time.UTC().Format(time.DateTime), reason)
				return context.Cause(p.Context())
			}
			return nil
		},
		OnFailure: func(r cron.Run, reason string) {
			if strings.HasPrefix(reason, "panic: boom") {
				reason = "panic"
			}
			w.record("fail %s %s %s", r.Job, r.Time.UTC().Format(time.DateTime), reason)
		},
	}
}

func (w *cronWorld) record(format string, args ...any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seen = append(w.seen, event{time.Since(fuzzStart), fmt.Sprintf(format, args...)})
}

// saw reports whether the cron process did this at now.
func (w *cronWorld) saw(now time.Time, format string, args ...any) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Contains(w.seen, event{now.Sub(fuzzStart), fmt.Sprintf(format, args...)})
}

// start starts a cron process, of the next incarnation, from the last
// State, as a supervisor restarts one.
func (w *cronWorld) start() {
	w.inc++
	var jobs []cron.Job
	for i := range fuzzJobs {
		jobs = append(jobs, w.job(i, w.inc))
	}
	w.mu.Lock()
	resume := w.resume
	w.mu.Unlock()
	tab, err := cron.Start(w.n, cron.WithClock(cron.Spec{Jobs: jobs, Resume: resume, OnState: func(s *cronv1.State) {
		var last []string
		for name, ts := range s.GetLastRun() {
			last = append(last, name+"="+ts.AsTime().UTC().Format(time.DateTime))
		}
		slices.Sort(last)
		w.record("state %s", strings.Join(last, ","))
		w.mu.Lock()
		w.resume = s
		w.mu.Unlock()
	}}, w.clk.now))
	if err != nil {
		w.t.Fatal(err)
	}
	w.tab = tab

	now := time.Now()
	wall := w.clk.now().UTC()
	w.m.jobs = nil
	for i := range fuzzJobs {
		j := &mjob{i: i, since: wall}
		if last, ok := w.m.resume[fuzzJobs[i].name]; ok {
			j.last, j.since = last, time.Time{}
		}
		w.m.jobs = append(w.m.jobs, j)
	}
	w.m.checked = wall.Truncate(time.Minute).Add(-time.Minute)
	w.iterate(now)
	synctest.Wait()
}

// restart ends the cron process, and its runs with it, and starts another.
func (w *cronWorld) restart() {
	pid := w.tab.Addr().PID()
	if err := w.n.Exit(w.t.Context(), pid, "kill"); err != nil {
		w.t.Fatal(err)
	}
	// ErrNoProc: it ended before Wait looked.
	if _, err := w.n.Wait(w.t.Context(), pid); err != nil && !errors.Is(err, proc.ErrNoProc) {
		w.t.Fatal(err)
	}
	synctest.Wait()
	for _, r := range w.m.runs {
		if r.ending == "" {
			r.ending = "kill"
		}
		w.m.end(r, time.Now(), nil)
	}
	w.m.runs = nil
	w.start()
}

// control disables, enables, removes or adds back job i, and checks the
// answer against the reckoning's.
func (w *cronWorld) control(op byte, i int) {
	ctx := w.t.Context()
	name := fuzzJobs[i].name
	since := w.clk.now().UTC()
	if since.Before(w.m.checked) {
		since = w.m.checked
	}
	k := slices.IndexFunc(w.m.jobs, func(j *mjob) bool { return j.i == i })
	var err error
	switch op {
	case opDisable:
		err = w.tab.DisableJob(ctx, w.n, name)
		if k >= 0 {
			w.m.jobs[k].disabled = true
		}
	case opEnable:
		err = w.tab.EnableJob(ctx, w.n, name)
		if k >= 0 && w.m.jobs[k].disabled {
			w.m.jobs[k].disabled, w.m.jobs[k].since = false, since
		}
	default:
		if k >= 0 {
			err = w.tab.RemoveJob(ctx, w.n, name)
			w.m.jobs = slices.Delete(w.m.jobs, k, k+1)
		} else {
			err = w.tab.AddJob(ctx, w.n, w.job(i, w.inc))
			w.m.jobs = append(w.m.jobs, &mjob{i: i, since: since})
		}
	}
	var want error
	if k < 0 && op != opRemoveOrAdd {
		want = cron.ErrNoJob
	}
	w.answered(op, name, err, want)
}

// runJob asks for a run of job i, which is that of the minute the wall clock
// is in, by the job's clock, or that of its last run or its activation if one
// is later. One the job owes from before that minute starts first.
func (w *cronWorld) runJob(i int) {
	name, now := fuzzJobs[i].name, time.Now()
	err := w.tab.RunJob(w.t.Context(), w.n, name)
	synctest.Wait() // for launch, which asks what was seen
	want := cron.ErrNoJob
	if j := w.m.find(name); j != nil {
		wall := w.clk.now().UTC()
		due := localMinute(i, wall)
		if !j.disabled && !wall.Before(w.m.checked.Add(time.Minute)) {
			if t := w.owed(j, wall.Truncate(time.Minute)); !t.IsZero() && t.Before(due) {
				w.launch(now, j, t)
				j.last = t
				w.m.report(now)
			}
		}
		due = slices.MaxFunc([]time.Time{due, j.last, localMinute(i, j.since)}, time.Time.Compare)
		want = cron.ErrRunning
		if w.launch(now, j, due) {
			want, j.last = nil, due
			w.m.report(now)
		}
	}
	w.answered(opRun, name, err, want)
}

// answered checks the answer to op of the job called name, and has the
// process go round after it.
func (w *cronWorld) answered(op byte, name string, err, want error) {
	if !errors.Is(err, want) || (want == nil) != (err == nil) {
		w.broken = append(w.broken, fmt.Sprintf("Control: %v: op %d of %s answered %v, want %v", time.Since(fuzzStart), op, name, err, want))
	}
	w.iterate(time.Now())
	synctest.Wait()
}

// iterate is a round of the process's loop at now: what is past its
// Timeout told to exit, the minute checked if the wall clock is past it,
// the ends of runs heard of, and when it goes round next.
func (w *cronWorld) iterate(now time.Time) {
	m := &w.m
	for _, r := range m.runs {
		if !r.deadline.IsZero() && !now.Before(r.deadline) {
			r.deadline = time.Time{}
			if r.ending == "" {
				r.ending = cron.ReasonTimeout
			}
		}
	}
	wall := now.UTC().Add(time.Duration(w.clk.off.Load()))
	if !wall.Before(m.checked.Add(time.Minute)) {
		w.tick(now, wall.Truncate(time.Minute))
	}
	m.runs = slices.DeleteFunc(m.runs, func(r *mrun) bool {
		if r.ending == "" {
			return false
		}
		m.end(r, now, m.find(fuzzJobs[r.i].name))
		return true
	})
	d := min(m.checked.Add(time.Minute).Sub(wall), time.Minute)
	for _, r := range m.runs {
		if !r.deadline.IsZero() {
			d = min(d, r.deadline.Sub(now))
		}
	}
	m.wake = now.Add(d)
}

// tick starts the runs due by minute, as the process does at now.
func (w *cronWorld) tick(now, minute time.Time) {
	m := &w.m
	started := false
	for _, j := range m.jobs {
		if j.disabled {
			continue
		}
		due := w.owed(j, minute)
		if due.IsZero() {
			continue
		}
		started, j.last = true, due
		w.launch(now, j, due)
	}
	m.checked = minute
	if started {
		m.report(now)
	}
}

// owed is the run j owes at minute, zero for none.
func (w *cronWorld) owed(j *mjob, minute time.Time) time.Time {
	fj := fuzzJobs[j.i]
	// In a fixed zone each tick covers the preceding minute, open on the left.
	from := minute.Add(-fj.deadline - time.Minute).In(fj.loc)
	var due time.Time
	for t := w.scheds[j.i].Next(from); !t.IsZero() && !t.After(minute); t = w.scheds[j.i].Next(t) {
		if t.After(j.last) && t.After(j.since) {
			due = t.UTC()
		}
	}
	return due
}

// localMinute is the minute t is in on job i's clock.
func localMinute(i int, t time.Time) time.Time {
	l := t.In(fuzzJobs[i].loc)
	return time.Date(l.Year(), l.Month(), l.Day(), l.Hour(), l.Minute(), 0, 0, l.Location()).UTC()
}

// launch starts j's run due at due, unless Forbid keeps it from starting.
func (w *cronWorld) launch(now time.Time, j *mjob, due time.Time) bool {
	m, fj := &w.m, fuzzJobs[j.i]
	prev := slices.DeleteFunc(slices.Clone(m.runs), func(r *mrun) bool { return r.i != j.i })
	if len(prev) > 0 && fj.overlap == cron.Forbid {
		return false
	}
	if fj.overlap == cron.Replace {
		for _, r := range prev {
			// A late run that RunJob had start first may end by itself before
			// it is told to, in the same instant: either is as promised.
			if r.ending == "" || w.saw(now, "fail %s %s %s", fj.name, r.due.Format(time.DateTime), cron.ReasonReplaced) {
				r.ending = cron.ReasonReplaced
			}
		}
	}
	m.add(now, "start %s %s %d", fj.name, due.Format(time.DateTime), w.inc)
	r := &mrun{i: j.i, due: due}
	if fj.timeout > 0 {
		r.deadline = now.Add(fj.timeout)
	}
	switch w.modes[j.i].Load() {
	case modeOK:
		r.ending = proc.ReasonNormal
	case modeFail:
		r.ending = "failed"
	case modePanic:
		r.ending = "panic"
	case modeHang:
		r.hang = true
	}
	m.runs = append(m.runs, r)
	return true
}

// report is the State reported at now: each job's last run.
func (m *reckoning) report(now time.Time) {
	var last []string
	m.resume = map[string]time.Time{}
	for _, j := range m.jobs {
		if !j.last.IsZero() {
			name := fuzzJobs[j.i].name
			m.resume[name] = j.last
			last = append(last, name+"="+j.last.Format(time.DateTime))
		}
	}
	slices.Sort(last)
	m.add(now, "state %s", strings.Join(last, ","))
}

func (m *reckoning) find(name string) *mjob {
	if k := slices.IndexFunc(m.jobs, func(j *mjob) bool { return fuzzJobs[j.i].name == name }); k >= 0 {
		return m.jobs[k]
	}
	return nil
}

// end is r ending at now, told to j, the job of its name, if there is one.
func (m *reckoning) end(r *mrun, now time.Time, j *mjob) {
	name, due := fuzzJobs[r.i].name, r.due.Format(time.DateTime)
	if r.hang {
		m.add(now, "end %s %s %s", name, due, r.ending)
	}
	if j != nil && r.ending != proc.ReasonNormal {
		m.add(now, "fail %s %s %s", name, due, r.ending)
	}
}

func (m *reckoning) add(now time.Time, format string, args ...any) {
	m.want = append(m.want, event{now.Sub(fuzzStart), fmt.Sprintf(format, args...)})
}

// fuzzStart is when a FuzzCron world starts: its events count from it.
var fuzzStart = time.Date(2026, 9, 28, 10, 7, 30, 250_000_000, time.UTC)

// check compares what the cron process did with what the reckoning says, and
// fails with the promise first broken.
func (w *cronWorld) check() {
	w.mu.Lock()
	seen := slices.Clone(w.seen)
	w.mu.Unlock()
	order := func(a, b event) int { return cmp.Or(cmp.Compare(a.at, b.at), strings.Compare(a.what, b.what)) }
	slices.SortFunc(seen, order)
	want := slices.SortedFunc(slices.Values(w.m.want), order)
	// What one did and the other not, merged in order: the first says
	// which promise broke.
	var diff []string
	var first event
	for i, k := 0, 0; i < len(seen) || k < len(want); {
		var c int
		switch {
		case i == len(seen):
			c = 1
		case k == len(want):
			c = -1
		default:
			c = order(seen[i], want[k])
		}
		var e event
		switch {
		case c == 0:
			i, k = i+1, k+1
			continue
		case c < 0:
			e, i = seen[i], i+1
			diff = append(diff, "did "+e.String())
		default:
			e, k = want[k], k+1
			diff = append(diff, "not "+e.String())
		}
		if first.what == "" {
			first = e
		}
	}
	if len(diff) > 0 {
		w.broken = append(w.broken, fmt.Sprintf("%s: %s", promise(first.what), strings.Join(diff[:min(len(diff), 4)], "; ")))
	}
	if len(w.broken) > 0 {
		w.t.Fatalf("%q", w.broken)
	}
}

// promise names what an event of kind what keeps.
func promise(what string) string {
	switch kind, _, _ := strings.Cut(what, " "); kind {
	case "start":
		return "Runs"
	case "end":
		return "Ends"
	case "fail":
		return "OnFailure"
	default:
		return "State"
	}
}
