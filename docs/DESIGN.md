# Design

A cron process runs jobs on crontab schedules: a process the application
starts, whose runs are processes of their own. It uses proc's public API
alone, as `pubsub` and `groups` do, and leader's singleton for a job once
in a cluster, which it does not import.

It is floatdrop/grpcproc v0.17.0's cron package on braid.services/proc;
[CHANGES.md](../CHANGES.md) says what changed. What it promises, and the
tests that hold it to that, are in [INVARIANTS.md](INVARIANTS.md).

```go
jobs, err := cron.Start(node, cron.Spec{Jobs: []cron.Job{
	{Name: "report", Spec: "0 6 * * MON-FRI", Location: berlin, Action: cron.Send(reporter, &reportv1.Make{})},
}})
err = jobs.DisableJob(ctx, p, "report") // from any node
```

## A process, not a service of the node

The application starts the cron process (`Start`, or `Child` under a
supervisor), so it has a PID, a lifecycle and an inspect map, and proc
starts nothing for it. It waits on nothing but its mailbox and the clock:
it calls no one, and a reply to a caller on another node goes from a
goroutine of its own, as `Msg.Reply` waits for the dial to a node it has
no link to yet, which on its goroutine would hold up the minute.

## Every run is a process

A run is spawned with `SpawnMonitor` and `LinkParent`, labelled
`cron:<job>`. Its exit reason is its result: an error's text, a panic,
`timeout`, `replaced`, so a failure needs no channel of its own, and
`OnFailure` hears each from the run's `Down`. The cron process knows the
runs going, by job name, so a run due while one goes is allowed, skipped
(`Forbid`) or replaces it (`Replace`, an `Exit`); a `Timeout` is an `Exit`
too, and the run's `Deadline`, which its context ends at. A run ends with
its cron process, through its link.

A job removed while a run of it goes leaves the run going, to its
`Timeout`; its end is told to nobody, unless a job is added again under
its name, which counts the run as its own: for `Overlap` and its
`OnFailure`.

## The wall clock, once a minute

The process wakes at the start of each minute by the wall clock and
starts what is due, in each job's `Location`, UTC by default so that nodes
agree. `Next` finds a minute on the zone's clock: a minute clocks skip
does not exist, and one they repeat runs the first time only. A jump to
the next hour, day or month stops at a zone change: the new clock can
start partway through a matching hour. The difference in offsets at the
last change tells how long a repeated interval lasts.

`Next` looks up to 41 years ahead: February 29 on a given weekday, as
`0 0 * 2 SUN#5` names, comes as seldom as every 40 years.

Two clocks are in play, and each does what it is good at. The schedule is
the wall clock's, read through `now`, an unexported function a test
offsets to step the clock (`export_test.go`); a test runs in a synctest
bubble, whose timers keep its own time, as the monotonic clock does when
the wall clock steps. Waits and `Timeout`s are time elapsed: a run is told
to exit when its `Timeout` has passed, whichever way the wall clock
stepped meanwhile.

The process remembers the last minute it checked. A clock stepped back
starts nothing on a schedule until it is past that minute again, so no
minute runs twice, not even for a job added meanwhile. A wait is a minute
at most, so that a clock stepped back and put right is read again within a
minute, not when the minute checked comes round on it.

## Missed runs, and resuming

A run missed (the process was not running, or a leader changed, or the
process was held up past its minute) is skipped, unless its job has a
`StartingDeadline`: then the latest run missed within it starts, once,
however many were missed. The deadline counts from the minute a run was
due to the minute it starts in, on the job's clock, whose minutes a zone
whose offset is not whole minutes starts apart from UTC's. The first run
owed comes from one call of `Next`. If it is due now, the search ends.
Otherwise the search halves the span that can hold a later run, one
call of `Next` per step, then walks the last minute.

The process reports each job's last run, the minute it came due, as a
`cronv1.State`, to `OnState` whenever a run comes due: one that started,
by the schedule or `RunJob`, or one `Forbid` skipped. A run that could not
start, as when its node is stopping, did not come due, so a successor
starts it late within its deadline. A process started from a `State`
(`Resume`) owes each job what it missed since, and checks the minute it
starts in at once: a successor that takes over in the middle of a minute
starts the run due in it that its predecessor did not.

## Once in a cluster

A job runs once in a cluster when its cron process is a leader's
singleton, with `OnState` saving the `State` in the lease, which leader
replicates. `Lease.Save` does not wait for a majority, and `OnState` must
not block, so a run whose `State` had not reached a majority when its
leader fell may start again on the next one, and a deposed leader's cron
process goes on until its quorum check fails. An action that must not
repeat keys its effect on `Run.Time`, or fences with the lease's term.

A `Commit`, a hook called before a minute's runs that would wait for a
majority, would make a run at most once across leaders, at the price of
that wait each minute with runs, and of a run lost when its leader falls
after the commit. It is left for later.

## A run asked for

`RunJob` starts a run now: for a button in a console, or for what a program
does as it starts. Its caller could call the action instead, and then the
job's `Overlap` would not see it, nor its `Timeout`, `OnFailure`, `State` and
the process list, and each action would keep a lock of its own. So the cron
process starts it as it starts the schedule's: `start` is the same for both.

- **The answer is that it started.** The cron process waits for no run, so
  neither does the caller: how the run ends, `OnFailure` hears. `Forbid`
  refuses it with `ErrRunning`, where it skips a run of the schedule: here
  someone is there to be told, and nothing came due, so `State` is as it
  was. A run that cannot start, as when the node stops, is likewise an error
  to the caller alone.
- **Its `Time` is the minute it starts in.** `Run.Time` is the key an action
  that must not repeat uses, so it has to be one a run of the schedule would
  have. A run asked for twice in a minute, or in the minute the schedule ran
  it, has one key: a call tried again is a repeat, not a second effect. A
  `Time` to the second would tell the two apart, and make every such retry
  an effect more.
- **It is the job's last run.** `State` names its minute, so a successor does
  not start the schedule's run of that minute again, nor does the process
  itself, if that run has yet to start: the call may be taken before the
  minute is checked, or before the schedule's run of it is due, in a zone
  whose minutes start apart from UTC's.
- **It takes no other run's place.** A missed run starts only if none came
  due since, so one still owed would be lost to it: with the host suspended
  or the clock stepped forward, the minutes between are yet to be checked. So
  the job's latest run owed starts first, if it is of a minute before this
  one, and a job with `Forbid` answers `ErrRunning`: the run asked for would
  overlap it. If the schedule names this minute, the run asked for is the one
  it owes, for the ones missed before too, as the schedule starts one however
  many were missed. Other jobs are not looked at: their runs start as the
  process checks the minute, next.
- **It is never of a minute before the job's last run, or its activation.**
  By a clock stepped back it would be. The `State` would then go back, or
  name a job that has not run by a minute before it was added or enabled,
  and a successor would owe it what came between. `Time` is then the later
  of the two, an activation counted, as for the schedule, no earlier than
  the last minute checked by then. For a job active before, that minute is
  no bound: after a clock that jumped ahead is put right, it is yet to come.
  A run of it would be one the job never had, and a successor would start
  none of the schedule's until then. A job activated while the clock is
  ahead is held until that minute all the same: its schedule owes none
  before, and a run asked for is of it.
- **A disabled job runs.** `Disabled` is about the schedule, and the request
  is explicit. A job with no schedule, run on demand only, is one that is
  disabled.

## Changing jobs

A `Crontab` is the cron process's address. `EnableJob`, `DisableJob`,
`RemoveJob` and `RunJob` are calls of a `braid.cron.v1.Control`, from any
node, and so is a console's: the Inspector's `Call` reaches a cron process
with one, with nothing of cron's own. `AddJob` takes Go functions, which
no message carries: it puts the job in a table of the package's under an
id, which its `Control` names, and the cron process takes it from there.
So it works from the cron process's node alone, this incarnation of it: an
`add` from anywhere else is refused, and one that names an id `AddJob` did
not hand over finds no job.

A job added or enabled owes nothing from before: its runs are due from the
next local minute after both the change and the last tick. A restart
starts again from its `Spec`'s jobs, resumed from the last `State`: what
was added, removed, enabled or disabled since is as the `Spec` has it. A
job added again is a new one, and until it runs the `State` does not name
what ran under its name before: a process restarted on a clock stepped
back may start one of those minutes again.

`actor.ChildInstance` binds the resume state and inspect function to one
supervised child across its restarts. Two children built from the same
spec share neither. `Start` and `Child` copy `Resume`, and `OnState` gets
its own snapshot, so callers cannot change the restart state.

## Why there is no model

What the package promises shows from outside, in which runs start, how
each ends, what `OnFailure` hears and what `State` says, and two fuzzers
check it on every run against a reckoning of their own. `FuzzNext` reads
`Parse`'s doc apart from `Parse`, and walks minute by minute what the
reading names: `Parse` must refuse what the doc names no schedule by, and
`Next` must find the walk's first minute. `FuzzCron` drives a cron process
in a synctest bubble through time passing, clock steps, runs that fail,
panic or hang, jobs run on demand and changed, and restarts, and works out
from each job's `Schedule` alone when the process wakes, which run each
minute owes and how each ends. A TLA+ model would check the same few
decisions again; it comes if a bug put back escapes both.

## What is left open

- `Commit`, for a run at most once across leaders.
- A job's `Disabled` kept in `State`, so that a job disabled from a
  console stays disabled when its cron process restarts or its leader
  changes.
