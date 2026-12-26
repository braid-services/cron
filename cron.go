package cron

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"braid.services/actor"
	cronv1 "braid.services/cron/proto/braid/cron/v1"
	"braid.services/proc"
)

// Job is a task run on a schedule.
type Job struct {
	// Name identifies the job in its cron process. It must be nonempty UTF-8.
	Name string
	// Spec is when the job runs, in crontab syntax: see Parse.
	Spec string
	// Location is the time zone Spec is read in. Nil means UTC, so that
	// the nodes of a cluster read a spec alike whatever their own zone.
	Location *time.Location
	// Action is what a run does.
	Action Action
	// Overlap says what happens when a run is due while the job's previous
	// run still goes. By default, Allow.
	Overlap Overlap
	// Timeout, if positive, bounds a run: one that outlives it is told to
	// exit, with reason "timeout". It is measured as time elapsed, whatever
	// the wall clock does meanwhile.
	Timeout time.Duration
	// StartingDeadline, if positive, is how late a run may start, from the
	// minute it was due to the minute it starts in. A run missed while the
	// cron process was not running (a node restarted, a leader changed) or
	// was held up starts late if it is still within the deadline, once
	// however many of the job's runs were missed. By default a missed run
	// is skipped.
	StartingDeadline time.Duration
	// Disabled keeps the job off its schedule until EnableJob. RunJob runs
	// it all the same.
	Disabled bool
	// OnFailure, if set, is told of every run that ends with a reason
	// other than normal: the error its Action returned, a panic, "timeout"
	// or "replaced". It runs on the cron process's goroutine, so it must not
	// block.
	OnFailure func(r Run, reason string)
}

// Run is one run of a job, as its Action sees it.
type Run struct {
	Job string
	// Time is the minute the run was due, in its job's Location. A run
	// that starts late, within its job's StartingDeadline, keeps it. One
	// that RunJob starts was due as it starts: see RunJob.
	Time time.Time
	// Deadline is when the run is told to exit, from its job's Timeout:
	// zero for a job with none.
	Deadline time.Time
}

// context is the run's context: its process's, which is cancelled when the
// run is told to exit, ending at its Deadline, so that a call made with it
// carries the time left to the callee.
func (r Run) context(p *proc.Process[proto.Message]) (context.Context, context.CancelFunc) {
	if r.Deadline.IsZero() {
		return p.Context(), func() {}
	}
	return context.WithDeadline(p.Context(), r.Deadline)
}

// Action is what a run does, in a process of its own spawned by the cron
// process and linked to it: its return is the run's exit reason. A run
// told to exit (Overlap Replace, Timeout, or the cron process ending) has
// its context cancelled. A run that returns context.DeadlineExceeded once
// its Deadline has passed ends with reason "timeout", as one told to exit
// at its Deadline does.
type Action func(p *proc.Process[proto.Message], r Run) error

// Func is an Action that calls fn with the run's context, which ends at the
// run's Deadline.
func Func(fn func(ctx context.Context, r Run) error) Action {
	return func(p *proc.Process[proto.Message], r Run) error {
		ctx, cancel := r.context(p)
		defer cancel()
		return fn(ctx, r)
	}
}

// Send is an Action that sends what msg builds for the run to to. The run
// succeeds once the message is sent: what its receiver makes of it is the
// receiver's. A first send to a node with no link yet waits for the dial
// within the run's Deadline.
func Send[N proto.Message](to proc.Addr[N], msg func(Run) N) Action {
	return func(p *proc.Process[proto.Message], r Run) error {
		ctx, cancel := r.context(p)
		defer cancel()
		return to.Send(ctx, p, msg(r))
	}
}

// Call is an Action that calls to with what req builds for the run. The run
// succeeds when to answers without an error, and fails with the error
// otherwise; the job's Timeout bounds the wait, and to sees the run's
// Deadline as the call's.
func Call[N proto.Message](to proc.Addr[N], req func(Run) N) Action {
	return func(p *proc.Process[proto.Message], r Run) error {
		ctx, cancel := r.context(p)
		defer cancel()
		_, err := to.Call[proto.Message](ctx, p, req(r))
		return err
	}
}

// Overlap says what a job does when a run is due while its previous run
// still goes.
type Overlap uint8

const (
	// Allow starts the run beside the previous one.
	Allow Overlap = iota
	// Forbid skips the run: the previous one goes on.
	Forbid
	// Replace tells the previous run to exit, with reason "replaced", and
	// starts the new one.
	Replace
)

var overlaps = [...]string{"allow", "forbid", "replace"}

func (o Overlap) String() string {
	if int(o) < len(overlaps) {
		return overlaps[o]
	}
	return "Overlap(" + strconv.Itoa(int(o)) + ")"
}

// The exit reasons the cron process gives the runs it tells to exit.
const (
	ReasonTimeout  = "timeout"
	ReasonReplaced = "replaced"
)

var (
	// ErrNoJob is the answer to a change to a job the cron process does
	// not have.
	ErrNoJob = errors.New("cron: no such job")
	// ErrJobExists is the answer to AddJob with a name the cron process
	// already has.
	ErrJobExists = errors.New("cron: a job has that name")
	// ErrRunning is the answer to RunJob of a job with Overlap Forbid whose
	// previous run still goes.
	ErrRunning = errors.New("cron: the job's previous run still goes")
)

// Spec describes a cron process.
type Spec struct {
	// Jobs run from the start of the minute after the process starts.
	Jobs []Job
	// Resume is the State an earlier cron process reported through
	// OnState: each job's last run, from which a job with a
	// StartingDeadline catches up on what it missed since. Start and Child
	// take a copy.
	Resume *cronv1.State
	// OnState, if set, is given its own copy of the State every time a job's
	// run comes due, or RunJob starts one. It runs on the cron process's
	// goroutine, so it must not block. A cron process that a supervisor
	// restarts resumes from the last State it reported, whether OnState is
	// set or not.
	OnState func(*cronv1.State)

	// now is the wall clock: time.Now, unless a test steps it.
	now func() time.Time
}

// Start checks spec and spawns a cron process for it on n, and returns its
// Crontab. opts apply to the process: a name, to reach it by.
func Start(n *proc.Node, spec Spec, opts ...proc.SpawnOption) (Crontab, error) {
	s, err := build(spec)
	if err != nil {
		return Crontab{}, err
	}
	a, err := n.Spawn(s.run, s.options(opts)...)
	return Crontab{a}, err
}

// Crontab addresses a cron process, and changes its jobs: what Start
// returns, or Named finds. from, in each of its methods, is who asks: the
// Node, or a Process from inside its handler (proc.Self(ctx) in an actor's),
// as for proc.Addr.Call.
type Crontab struct {
	addr proc.Addr[*cronv1.Control]
}

// Named addresses the cron process registered as name on node.
func Named(node, name string) Crontab {
	return Crontab{proc.Named[*cronv1.Control](node, name)}
}

// Addr returns the address of the cron process, to monitor it, link to it,
// or ask it to exit.
func (c Crontab) Addr() proc.Addr[*cronv1.Control] { return c.addr }

func (c Crontab) String() string { return c.addr.String() }

// Child checks spec and returns a child for a supervisor, registered as
// name unless name is empty, that runs a cron process for it. A restart
// starts again from spec's jobs, resumed from the last State: jobs added,
// removed, enabled or disabled since are as spec has them. Each child
// built from the returned spec keeps its own State.
func Child(name string, spec Spec, opts ...proc.SpawnOption) (actor.ChildSpec, error) {
	s, err := build(spec)
	if err != nil {
		return actor.ChildSpec{}, err
	}
	opts = slices.Clone(opts)
	return actor.ChildInstance(name, func() (func(*proc.Process[*cronv1.Control]) error, []proc.SpawnOption) {
		child := *s
		return child.run, child.options(opts)
	}), nil
}

// AddJob adds job to the cron process. from must be on its node: a job
// holds Go functions, which no message can carry, and the cron process
// refuses a caller of another node. The job's runs are due from the minute
// after it is added. An AddJob that fails with its ctx may have added the
// job, as any call that ends so may have been handled.
func (c Crontab) AddJob(ctx context.Context, from proc.Caller, job Job) error {
	j, err := newJob(job)
	if err != nil {
		return err
	}
	id := requestID.Add(1)
	requests.Store(id, j)
	defer requests.Delete(id)
	return c.control(ctx, from, &cronv1.Control{Op: &cronv1.Control_Add{Add: id}})
}

// RemoveJob removes the job called name, from any node. Its runs already
// going go on, each until it ends or its Timeout; a job added again under
// the name counts them as its own.
func (c Crontab) RemoveJob(ctx context.Context, from proc.Caller, name string) error {
	return c.control(ctx, from, &cronv1.Control{Op: &cronv1.Control_Remove{Remove: name}})
}

// EnableJob runs a disabled job again, from the minute after. Runs it
// missed while disabled are not caught up.
func (c Crontab) EnableJob(ctx context.Context, from proc.Caller, name string) error {
	return c.control(ctx, from, &cronv1.Control{Op: &cronv1.Control_Enable{Enable: name}})
}

// DisableJob keeps a job but runs it on its schedule no more until
// EnableJob. Its runs already going go on.
func (c Crontab) DisableJob(ctx context.Context, from proc.Caller, name string) error {
	return c.control(ctx, from, &cronv1.Control{Op: &cronv1.Control_Disable{Disable: name}})
}

// RunJob starts a run of the job called name now, from any node, under its
// Overlap and its Timeout, and returns once it has started: how it ends,
// OnFailure hears. With Overlap Forbid it is ErrRunning, and no run, while
// the job's previous run goes. A disabled job runs too, and stays disabled.
//
// The run's Time is the current minute on the job's clock, or a later one if
// that clock has stepped back: the minute of the job's last run, or the one
// after which its schedule runs it since it was added or enabled. It counts
// as the run of that minute, in the State too: a scheduled one still to start
// in it does not, and one that has started has the same Time. The latest run
// the job still owes, by its StartingDeadline, starts first if it is of a
// minute before: with Overlap Forbid, RunJob is then ErrRunning.
//
// A RunJob that fails with its ctx may have started the run, as any call that
// ends so may have been handled.
func (c Crontab) RunJob(ctx context.Context, from proc.Caller, name string) error {
	return c.control(ctx, from, &cronv1.Control{Op: &cronv1.Control_Run{Run: name}})
}

// requests holds the jobs AddJob hands to cron processes, by id.
var (
	requests  sync.Map
	requestID atomic.Uint64
)

// control calls the cron process with op. Its answer, ErrNoJob, ErrJobExists
// or ErrRunning, comes back as a *proc.RemoteError, which is that sentinel
// to errors.Is.
func (c Crontab) control(ctx context.Context, from proc.Caller, op *cronv1.Control) error {
	_, err := c.addr.Call[*emptypb.Empty](ctx, from, op)
	return err
}

// job is a Job as a cron process holds it.
type job struct {
	Job
	sched *Schedule
	// since excludes runs through activation or a later minute already checked.
	since time.Time
	// last is the minute the job's last run was due.
	last    time.Time
	failure string // why the last run to end failed, if it did
}

type run struct {
	pid      proc.PID
	r        Run       // r.Job names the job whose run it is
	deadline time.Time // when it is told to exit, if the job has a Timeout
}

func newJob(j Job) (*job, error) {
	if j.Name == "" {
		return nil, errors.New("cron: a job needs a Name")
	}
	if !utf8.ValidString(j.Name) {
		return nil, errors.New("cron: a job needs a valid UTF-8 Name")
	}
	sched, err := parse(j.Spec)
	switch {
	case err != nil:
		return nil, fmt.Errorf("cron: job %q: %w", j.Name, err)
	case j.Action == nil:
		return nil, fmt.Errorf("cron: job %q has no Action", j.Name)
	case int(j.Overlap) >= len(overlaps):
		return nil, fmt.Errorf("cron: job %q: unknown %v", j.Name, j.Overlap)
	case j.Timeout < 0, j.StartingDeadline < 0:
		return nil, fmt.Errorf("cron: job %q: a negative Timeout or StartingDeadline", j.Name)
	}
	j.Location = cmp.Or(j.Location, time.UTC)
	return &job{Job: j, sched: sched}, nil
}

// fresh is a copy of j with nothing run yet, for a process to start from.
func (j *job) fresh(since time.Time) *job {
	return &job{Job: j.Job, sched: j.sched, since: since}
}

// at is j's run of the minute due, started now.
func (j *job) at(due time.Time) Run {
	r := Run{Job: j.Name, Time: due}
	if j.Timeout > 0 {
		r.Deadline = time.Now().Add(j.Timeout)
	}
	return r
}

// minute is the start of the minute now is in on the job's clock, which a
// zone whose offset is not whole minutes starts apart from UTC's.
func (j *job) minute(now time.Time) time.Time {
	w := now.In(j.Location).Truncate(time.Second) // offsets are whole seconds
	return w.Add(-time.Duration(w.Second()) * time.Second)
}

// due is the latest minute up to now at which a run of j was due and may
// still start: now itself, or, within the job's StartingDeadline, one it
// missed. now is a whole minute of UTC's.
func (j *job) due(now time.Time) (time.Time, bool) {
	minute := j.minute(now)
	lo := later(later(j.last, j.since), minute.Add(-j.StartingDeadline).Add(-time.Nanosecond)).In(j.Location)
	due := j.sched.Next(lo)
	if due.IsZero() || due.After(now) {
		return time.Time{}, false
	}
	// The latest run is in [due, hi]. Halve long spans; in the last
	// minute ask directly for the run after due.
	for hi := now; due.Before(hi); {
		after := due
		if span := hi.Sub(due); span > time.Minute { //nomutant:conditionals-boundary,conditionals-negation only the number of probes changes
			after = due.Add(span / 2)
		}
		if next := j.sched.Next(after); next.IsZero() || next.After(hi) {
			hi = after
		} else {
			due = next
		}
	}
	return due, true
}

// later is the later of a and b, as max is of what it takes.
func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// process is what Start and Child spawn, again at every restart.
type process struct {
	jobs    []*job
	onState func(*cronv1.State)
	now     func() time.Time
	// resume is the last State: Spec's, then what the process reported.
	resume *cronv1.State
	// cur is the running process's state, for inspect, which proc runs on
	// that process's own goroutine.
	cur *cron
}

func build(spec Spec) (*process, error) {
	s := &process{onState: spec.OnState, resume: proto.CloneOf(spec.Resume), now: spec.now}
	if s.now == nil {
		s.now = time.Now
	}
	seen := map[string]bool{}
	for _, jb := range spec.Jobs {
		j, err := newJob(jb)
		if err != nil {
			return nil, err
		}
		if seen[j.Name] {
			return nil, fmt.Errorf("cron: two jobs named %q", j.Name)
		}
		seen[j.Name] = true
		s.jobs = append(s.jobs, j)
	}
	return s, nil
}

func (s *process) options(opts []proc.SpawnOption) []proc.SpawnOption {
	return append([]proc.SpawnOption{proc.WithLabel("cron"), proc.WithInspect(s.inspect)}, opts...)
}

func (s *process) inspect() map[string]string { return s.cur.inspect() }

func (s *process) run(p *proc.Process[*cronv1.Control]) error {
	now := s.now()
	// The minute it starts in is checked at once: a job resumed from a
	// State may owe a run due in it, which the process that reported the
	// State did not start. A job it did not resume is owed nothing yet.
	c := &cron{p: p, now: s.now, checked: now.Truncate(time.Minute).Add(-time.Minute), report: s.report, runs: map[proc.Ref]*run{}}
	for _, j := range s.jobs {
		f := j.fresh(now)
		if t, ok := s.resume.GetLastRun()[j.Name]; ok {
			// It ran before this process: what it missed since is owed.
			f.last, f.since = t.AsTime().In(j.Location), time.Time{}
		}
		c.jobs = append(c.jobs, f)
	}
	s.cur = c
	return c.loop()
}

func (s *process) report(st *cronv1.State) {
	s.resume = st
	if s.onState != nil {
		s.onState(proto.CloneOf(st))
	}
}

// cron is a running cron process. It is touched by its own goroutine only.
type cron struct {
	p    *proc.Process[*cronv1.Control]
	now  func() time.Time
	jobs []*job
	// runs are the runs going, a removed job's included.
	runs map[proc.Ref]*run
	// checked is the last minute whose due runs have started.
	checked time.Time
	report  func(*cronv1.State)
}

func (c *cron) loop() error {
	for {
		c.expire()
		now := c.now()
		if c.overdue(now) {
			c.tick(now.Truncate(time.Minute))
			continue
		}
		m, err := c.p.ReceiveTimeout(c.wait(now))
		switch {
		case errors.Is(err, context.DeadlineExceeded): // the clock is read again
		case err != nil:
			return err
		case m.Down != nil:
			c.ended(*m.Down)
		case m.IsCall():
			err := c.control(m)
			if c.local(m.From) {
				_ = m.Reply(&emptypb.Empty{}, err)
			} else {
				// Reply waits for the dial to a caller's node with no link
				// from this one yet: the minute does not.
				go func() { _ = m.Reply(&emptypb.Empty{}, err) }()
			}
		default:
			c.p.Log().Warn("cron: dropped a message sent without a call", "from", m.From)
		}
	}
}

// wait is how long the process has until it has something to do: the next
// minute by the wall clock, or a run's Timeout by the time elapsed. It
// reads the wall clock again within a minute, so that it sees a step back
// put right.
func (c *cron) wait(now time.Time) time.Duration {
	d := min(c.checked.Add(time.Minute).Sub(now), time.Minute)
	for _, r := range c.runs {
		if !r.deadline.IsZero() {
			d = min(d, time.Until(r.deadline))
		}
	}
	return d
}

// local reports whether pid is of this process's node, this incarnation.
func (c *cron) local(pid proc.PID) bool {
	return proc.NodeID{Name: pid.Node, Incarnation: pid.Incarnation} == c.p.Node().ID()
}

// going yields the active runs of name, including a removed job's.
func (c *cron) going(name string) iter.Seq[*run] {
	return func(yield func(*run) bool) {
		for _, r := range c.runs {
			if r.r.Job == name && !yield(r) {
				return
			}
		}
	}
}

// overdue reports whether the minute now is in is yet to be checked.
func (c *cron) overdue(now time.Time) bool {
	return !now.Before(c.checked.Add(time.Minute))
}

// tick starts the runs due by now, a minute.
func (c *cron) tick(now time.Time) {
	came := false
	for _, j := range c.jobs {
		if j.Disabled {
			continue
		}
		if due, ok := j.due(now); ok && c.launch(j, due) {
			came = true
		}
	}
	c.checked = now
	if came {
		c.report(c.state())
	}
}

// launch starts j's run of the schedule due at due, and reports whether it
// came due. One that Overlap Forbid skips did all the same; one that cannot
// start, as when the node stops, did not: a successor may start it late.
func (c *cron) launch(j *job, due time.Time) bool {
	r := j.at(due)
	switch err := c.start(j, r); {
	case err == nil:
	case errors.Is(err, ErrRunning):
		c.p.Log().Info("cron: skipped a run, the previous one still goes", "job", j.Name, "due", due)
		j.last = due
	default:
		c.failed(j, r, err.Error())
		return false
	}
	return true
}

// start starts r, j's run, which is then j's last. With Overlap Forbid it is
// ErrRunning while a run of j goes.
func (c *cron) start(j *job, r Run) error {
	switch j.Overlap {
	case Forbid:
		for range c.going(j.Name) {
			return ErrRunning
		}
	case Replace:
		for old := range c.going(j.Name) {
			_ = c.p.Exit(old.pid, ReasonReplaced)
		}
	}
	action := j.Action
	a, ref, err := c.p.SpawnMonitor(func(p *proc.Process[proto.Message]) error {
		err := action(p, r)
		// The run's context got to its Deadline before the cron process
		// told it to exit: the same end, for the same reason.
		if !r.Deadline.IsZero() && errors.Is(err, context.DeadlineExceeded) && !time.Now().Before(r.Deadline) {
			return &proc.ExitError{Reason: ReasonTimeout}
		}
		return err
	}, proc.LinkParent(), proc.WithLabel("cron:"+j.Name))
	if err != nil {
		return err
	}
	j.last = r.Time
	c.runs[ref] = &run{pid: a.PID(), r: r, deadline: r.Deadline}
	return nil
}

// expire tells the runs past their Timeout to exit.
func (c *cron) expire() {
	for _, r := range c.runs {
		if !r.deadline.IsZero() && time.Until(r.deadline) <= 0 {
			r.deadline = time.Time{}
			_ = c.p.Exit(r.pid, ReasonTimeout)
		}
	}
}

// ended handles a run's Down, told to the job of its name, if there is one.
func (c *cron) ended(d proc.Down) {
	r := c.runs[d.Ref]
	delete(c.runs, d.Ref)
	j := c.find(r.r.Job)
	switch {
	case j == nil:
	case d.Reason == proc.ReasonNormal:
		j.failure = ""
	default:
		c.failed(j, r.r, d.Reason)
	}
}

func (c *cron) failed(j *job, r Run, reason string) {
	j.failure = reason
	c.p.Log().Warn("cron: a run failed", "job", j.Name, "due", r.Time, "reason", reason)
	if j.OnFailure != nil {
		j.OnFailure(r, reason)
	}
}

func (c *cron) control(m proc.Msg[*cronv1.Control]) error {
	now := c.now()
	// A clock step back does not reopen a minute already checked.
	since := later(c.checked, now)
	switch op := m.Body.GetOp().(type) {
	case *cronv1.Control_Add:
		if !c.local(m.From) {
			return errors.New("cron: AddJob: only from the cron process's node")
		}
		v, ok := requests.Load(op.Add)
		if !ok {
			return errors.New("cron: AddJob: the job was withdrawn")
		}
		j := v.(*job)
		if c.find(j.Name) != nil {
			return ErrJobExists
		}
		c.jobs = append(c.jobs, j.fresh(since))
	case *cronv1.Control_Remove:
		if c.find(op.Remove) == nil {
			return ErrNoJob
		}
		c.jobs = slices.DeleteFunc(c.jobs, func(j *job) bool { return j.Name == op.Remove })
	case *cronv1.Control_Enable:
		j := c.find(op.Enable)
		if j == nil {
			return ErrNoJob
		}
		if j.Disabled {
			j.Disabled, j.since = false, since
		}
	case *cronv1.Control_Disable:
		j := c.find(op.Disable)
		if j == nil {
			return ErrNoJob
		}
		j.Disabled = true
	case *cronv1.Control_Run:
		j := c.find(op.Run)
		if j == nil {
			return ErrNoJob
		}
		minute := j.minute(now)
		// A run owed from before this minute starts first, as this one is the
		// job's last then. One due in it does not: this one stands for it.
		if c.overdue(now) && !j.Disabled {
			if due, ok := j.due(now.Truncate(time.Minute)); ok && due.Before(minute) && c.launch(j, due) {
				c.report(c.state())
			}
		}
		// A clock stepped back may be behind the job's last run, or behind its
		// activation, before which it owes nothing.
		if err := c.start(j, j.at(later(minute, later(j.last, j.minute(j.since))))); err != nil {
			return err
		}
		c.report(c.state())
	default:
		return errors.New("cron: a Control without an op")
	}
	return nil
}

func (c *cron) find(name string) *job {
	if i := slices.IndexFunc(c.jobs, func(j *job) bool { return j.Name == name }); i >= 0 {
		return c.jobs[i]
	}
	return nil
}

// state is what a successor resumes from: each job's last run.
func (c *cron) state() *cronv1.State {
	st := &cronv1.State{LastRun: map[string]*timestamppb.Timestamp{}}
	for _, j := range c.jobs {
		if !j.last.IsZero() {
			st.LastRun[j.Name] = timestamppb.New(j.last)
		}
	}
	return st
}

// inspect publishes every job: its spec and zone, when it runs next and
// last ran, and how its runs are going.
func (c *cron) inspect() map[string]string {
	running := make(map[string]int, min(len(c.jobs), len(c.runs)))
	for _, r := range c.runs {
		running[r.r.Job]++
	}
	out := make(map[string]string, len(c.jobs))
	for _, j := range c.jobs {
		parts := []string{j.Spec + " " + j.Location.String()}
		switch next := j.sched.Next(later(c.checked, later(j.last, j.since)).In(j.Location)); {
		case j.Disabled:
			parts = append(parts, "disabled")
		case !next.IsZero():
			parts = append(parts, "next "+next.Format(time.RFC3339))
		}
		if !j.last.IsZero() {
			parts = append(parts, "last "+j.last.Format(time.RFC3339))
		}
		if n := running[j.Name]; n > 0 {
			parts = append(parts, "running "+strconv.Itoa(n))
		}
		if j.failure != "" {
			parts = append(parts, "failed: "+j.failure)
		}
		out[j.Name] = strings.Join(parts, ", ")
	}
	return out
}
