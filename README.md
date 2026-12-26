<p align="center"><img src="https://raw.githubusercontent.com/braid-services/.github/main/braid.svg" alt="" width="100%"></p>

# cron

[![CI](https://github.com/braid-services/cron/actions/workflows/ci.yml/badge.svg)](https://github.com/braid-services/cron/actions/workflows/ci.yml)
[![Coverage: 100%](https://img.shields.io/badge/coverage-100%25-brightgreen)](https://github.com/braid-services/cron/actions/workflows/ci.yml)

Jobs on crontab schedules for [braid.services/proc](https://github.com/braid-services/proc),
in a process the application starts. Each run is a process of its own, so
a run's exit reason is its result, a run due while the last one goes can
be skipped or replace it, and a slow one is told to exit. Once in a
cluster, it is a [braid.services/leader](https://github.com/braid-services/leader)
singleton. It uses only proc's public API.

```sh
go get braid.services/cron
```

Go 1.27.5 or later: before it, `time` misplaces a zone change on the last
days of some leap years.

**Pre-1.0.** Until 1.0 a minor release may change the API and the wire;
[CHANGES.md](CHANGES.md) says what changed and how to move, from
floatdrop/grpcproc v0.17.0's `cron` package included.

```go
c, err := cron.Start(node, cron.Spec{Jobs: []cron.Job{{
	Name:     "nightly-report",
	Spec:     "10 3 * * *",
	Location: berlin, // UTC if nil
	Action: cron.Call(reporter, func(r cron.Run) *reportv1.Make {
		return &reportv1.Make{Day: r.Time.Format(time.DateOnly)}
	}),
	Overlap:   cron.Forbid,
	Timeout:   10 * time.Minute,
	OnFailure: func(r cron.Run, reason string) { alerts.Page("report", reason) },
}}}, proc.WithName("cron"))

// or under a supervisor
child, err := cron.Child("cron", spec)
```

## Schedules

Five fields: minute, hour, day of month, month, day of week. Each is `*`
or a list of values, ranges and steps (`0,30`, `9-17`, `*/15`, `0-30/10`,
`5/20`, from 5 to the field's last value). Months and weekdays take names (`JAN`,
`mon-fri`); Sunday is `0` or `7`. When both day fields are restricted a
day matching either runs; when one starts with `*` a day must match both,
as in Vixie cron.

| Extension | Field | Means |
| --- | --- | --- |
| `L` | day of month | the month's last day |
| `5L` | day of week | the month's last Friday |
| `5#2` | day of week | the month's second Friday |
| `@hourly`, `@daily` (`@midnight`), `@weekly`, `@monthly`, `@yearly` (`@annually`) | whole spec | `0 * * * *`, `0 0 * * *`, `0 0 * * 0`, `0 0 1 * *`, `0 0 1 1 *` |

`cron.Parse(spec)` returns the `Schedule`, whose `Next(t)` is the first
minute after `t` it names, in `t`'s zone: a preview of when a job runs.

## Time zones and clock changes

A job's `Spec` is read in its `Location`, UTC when nil, so every node
reads it alike. A minute that clocks skip when they go forward does not
exist, and a job due then does not run that day. A minute they repeat
when they go back runs the first time only: `30 1 * * *` in New York runs
at 01:30 EDT on November 1, not again at 01:30 EST. `Next` gives the same
answers, so it previews exactly what runs.

The cron process checks the wall clock at the start of every minute. A
clock stepped back starts nothing on a schedule until it is past the last
minute checked again, so no minute runs twice; one stepped forward skips
the minutes between, as a process that was not running would. A `Timeout`
is time elapsed, whatever the wall clock does meanwhile.

## Runs

Each run is a process the cron process spawns, linked to it, so it ends
if the cron process does, and labelled `cron:<job>`. Its `Action` is one
of:

| Action | The run |
| --- | --- |
| `cron.Send(to, build)` | sends `build(run)` to `to`, and succeeds once sent |
| `cron.Call(to, build)` | calls `to`, on this node or another, and succeeds if the answer is not an error |
| `cron.Func(fn)` | runs `fn(ctx, run)`; `ctx` ends when the run is told to exit, or at its `Deadline` |
| any `func(*proc.Process[proto.Message], cron.Run) error` | is that process |

`Run.Time` is the minute the run was due, in the job's zone, and
`Run.Deadline` is when its `Timeout` runs out.

A run fails with any exit reason but `normal`: the error it returned, a
panic, `timeout` or `replaced`. `OnFailure` hears of it on the cron
process's goroutine, so it must not block, and the process logs it.

| `Overlap` | A run due while the job's previous run still goes |
| --- | --- |
| `Allow` (default) | starts beside it |
| `Forbid` | is skipped |
| `Replace` | starts at once, and the previous one is told to exit with `replaced` |

## Missed runs, and resuming

A run is due at the start of its minute. One missed while the cron
process was not running, or was held up, is skipped, unless the job has
a `StartingDeadline`: then the latest run it missed starts late, once, if
the minute it starts in is still within the deadline of the minute it was
due.

The process reports its `*cronv1.State`, the minute each job's last run
came due, through `Spec.OnState` whenever a run comes due, and a process
started with it as `Spec.Resume` owes each job what it missed since. It
checks the minute it starts in at once: a run due in it that the process
it takes over from did not start, starts then. A cron process a
supervisor restarts starts again from its `Spec`'s jobs, resumed from the
last `State` it reported.

A program on one node, with no leader to keep its `State`, keeps it
itself, in a file say, and catches up on what it missed while it was not
running. `OnState` runs on the cron process's goroutine and must not block,
so it leaves the write to another:

```go
states := make(chan *cronv1.State, 1)
go func() {
	for s := range states {
		if err := save(path, s); err != nil { // writes a new file, then renames it
			log.Print(err)
		}
	}
}()

last, err := load(path) // nil if there is no file yet
c, err := cron.Start(node, cron.Spec{
	Jobs:   jobs, // each with the StartingDeadline it may be late by
	Resume: last,
	OnState: func(s *cronv1.State) {
		select {
		case <-states: // one not written yet, that s takes the place of
		default:
		}
		states <- s
	},
})
```

A `State` not written when the program dies is lost, so a run may start
again: an action that must not repeat keys its effect on `Run.Time`. A job
in no `State` owes nothing, so the first time the program runs, `RunJob`
starts it without waiting for its schedule. The whole program is the
[package's example](example_test.go).

## Once in a cluster

Every node that starts a cron process runs its jobs. For a job that runs
once in the cluster, run the cron process as a leader's singleton, which
saves its `State` in the lease, and the next leader resumes from it:

```go
leader.Start(node, leader.Spec[*cronv1.State]{
	Cluster: leader.Cluster{Name: "cron", Voters: []string{"a", "b", "c"}},
	Store:   leader.File("/var/lib/app/cron.lease"),
	Singleton: func(l *leader.Lease[*cronv1.State], last *cronv1.State) (actor.ChildSpec, error) {
		return cron.Child("cron", cron.Spec{Jobs: jobs, Resume: last, OnState: func(s *cronv1.State) { _ = l.Save(s) }})
	},
})
```

That is once, not exactly once. `Lease.Save` does not wait for a
majority, and `OnState` must not block: a run whose `State` had not
reached a majority when its leader fell may start again on the next
leader, and a deposed leader's cron process goes on until it finds it has
lost its quorum. An action that must not repeat keys its effect on
`Run.Time`, or fences with `Lease.Term`.

## Changing jobs

```go
c.AddJob(ctx, node, job)           // only from c's node: a job holds Go functions
c.DisableJob(ctx, node, "nightly") // from any node
c.EnableJob(ctx, node, "nightly")  // runs from the next minute; nothing missed is caught up
c.RemoveJob(ctx, node, "nightly")
c.RunJob(ctx, node, "nightly")     // runs now

c = cron.Named("a", "cron") // a cron process by its node and name
```

`c` is a `cron.Crontab`, what `cron.Start` returns. Each change takes who
asks, the node or a process from inside its handler (`proc.Self(ctx)` in
an actor's), as an address's `Call` does, and fails with `cron.ErrNoJob`,
`cron.ErrJobExists` or `cron.ErrRunning` when it should. A removed job's
runs already going go on, each until it ends or its `Timeout`; how they
end is told to no one, unless a job is added again under the name, which
counts them as its own.

`RunJob` starts a run under the job's `Overlap` and `Timeout`, and returns
once it has started. With `Forbid` it fails with `cron.ErrRunning` while a
run of the job goes, and a run of the schedule due while this one goes is
skipped, so an action needs no lock of its own to run on a schedule and on
demand. A disabled job runs too, and stays disabled. The run's `Time` is
the minute it starts in, on the job's clock, and never one before the
job's last run, or before it was added or enabled; it counts as the run of
that minute: a run of the schedule in the same minute has the same `Time`,
or, if it has yet to start, does not. So an effect keyed on `Run.Time`
happens once a minute at most, however often the job is asked for. The
latest missed run that the job still owes, by its `StartingDeadline`,
starts first if it is of a minute before, and with `Forbid` it is then the
run that goes.

Changes last as long as the cron process. One its supervisor restarts, or
the next leader starts, runs its `Spec`'s jobs again, resumed from the
last `State`: a job disabled through a `Crontab` runs again, and one added
is gone.

## From a console

The cron process's inspect map, which `Node.Inspect` returns and
[braid.services/inspect](https://github.com/braid-services/inspect)
serves, lists every job: its spec and zone, when it runs next or that it
is disabled, when it last ran, how many runs are going, and why the last
to end failed. Through an Inspector made with `AllowActions()`, a console
runs, enables, disables or removes a job by calling the cron process with a
`braid.cron.v1.Control`, the message the methods above send:

```go
body, _ := anypb.New(&cronv1.Control{Op: &cronv1.Control_Run{Run: "nightly-report"}})
_, err := inspectv1.NewInspectorClient(conn).Call(ctx, &inspectv1.CallRequest{
	Target: &inspectv1.Target{Kind: &inspectv1.Target_Name{Name: "cron"}},
	Body:   body,
})
```

A console cannot add a job: `AddJob` alone hands its Go functions over.

## What is promised

- A job's run comes due once for each minute its `Schedule` names, from
  the minute after the job was added or enabled, or after the last run its
  `State` names; a minute clocks skip never, one they repeat the first
  time only, and none twice when the clock steps back.
- A missed run starts late only within its `StartingDeadline`, once, for
  the latest minute missed.
- `Forbid` skips a run while one of its job goes; `Replace` tells the one
  going to exit with `replaced`; a run past its `Timeout` is told to exit
  with `timeout`, its job removed or not; every run ends with its cron
  process.
- `OnFailure` hears every run of its job that ends with another reason
  than `normal`, with that reason.
- `RunJob` starts a run at once, a disabled job's too, unless `Forbid` keeps
  it from starting. It is the job's run of the minute it is on the job's
  clock, or of its last run's or its activation's if that is later: it stands
  for the schedule's of that minute, and takes the place of no other that is
  owed.
- `State` says, for each job, the last minute a run of it came due:
  started, by the schedule or `RunJob`, or skipped by `Forbid`.
- The cron process waits on nothing but its mailbox and the clock.

[docs/INVARIANTS.md](docs/INVARIANTS.md) has each, the code that keeps it,
and the proc invariants it builds on.

## How it is checked

Two fuzzers check the promises above against a reckoning of their own.
One reads `Parse`'s doc apart from `Parse` and walks minute by minute
what it names, through zones whose clocks go forward and back by an
hour, half an hour, or a part of a minute: `Next` must find the walk's
first minute. The other drives a cron process through time passing, the
clock stepped back and forward, runs that succeed, fail, panic or hang,
jobs run by `RunJob`, disabled, enabled, removed and added, and restarts
from the last `State`, and works out from each job's `Schedule` alone
which runs start, how each ends, what `OnFailure` hears and what `State`
says. Each bug of a list of those found in the code it was ported from,
or that the checks were written to catch, put back into the code, must
fail a test, and one that a fuzzer can reach must be found by it too.
Coverage is 100%, and mutation testing runs every week.

## Documentation

- The guide on braid.services: [schedules](https://braid.services/docs/schedules).
- [pkg.go.dev/braid.services/cron](https://pkg.go.dev/braid.services/cron):
  the API, each identifier with its contract, and a runnable example.
- [docs/DESIGN.md](docs/DESIGN.md): runs as processes, the two clocks,
  missed runs, once in a cluster, and why there is no model.
- [docs/INVARIANTS.md](docs/INVARIANTS.md): every promise, where the code
  keeps it, and the tests that fail when it breaks.
- [CHANGES.md](CHANGES.md): what changed, release by release.

## License

MIT: see [LICENSE](LICENSE).
