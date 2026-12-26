# Changes

## v0.7.1 (2026-12-26)

A run of a job on demand. Nothing breaks: the API, the wire and the `State`
format are v0.7.0's, with one call more. It requires what v0.7.0 did.

```sh
go get braid.services/cron@v0.7.1
```

### Added

- `Crontab.RunJob` starts a run of a job now, from any node, under its
  `Overlap` and `Timeout`: a console's button, or what a program does as it
  starts, needs no way around the cron process, and no lock of its own beside
  `Forbid`. It is `ErrNoJob` for a job there is not, and the new `ErrRunning`
  for one with `Forbid` whose previous run goes. A disabled job runs too. The
  run's `Time` is the minute it starts in, though on a clock stepped back none
  before the job's last run or its activation, and the `State` names it. It
  stands for the schedule's run of that minute; one missed before, and still
  owed, starts first. See [Changing jobs](README.md#changing-jobs).
- `braid.cron.v1.Control` has `run`, the call `RunJob` makes. A cron process
  of v0.7.0 or before answers it with the error `cron: a Control without an
  op`, and runs nothing. All else is as it was: nodes of both releases share
  a cluster, and each resumes from the other's `State`.
- The README shows how a program on one node, with no leader, keeps its
  `State`: [Missed runs, and resuming](README.md#missed-runs-and-resuming).

## v0.7.0 (2026-12-21)

Requires Go 1.27.5, whose `time` fixes the zone bounds that `Next` relies on
at the end of some leap years. `Next` itself is unchanged.

Requires actor and leader v0.7.0. The `braid.cron.v1` messages and
`State` format are unchanged. A cron process can resume from a state
saved by v0.6.0.

Requires [proc v0.7.0](https://github.com/braid-services/proc/releases/tag/v0.7.0).
`Receive` now reports an exit before queued mail. To finish queued work,
ask the process to stop with a message rather than calling `Exit`.

```sh
go get braid.services/cron@v0.7.0
```

## v0.6.0 (2026-12-16)

Requires actor and leader v0.6.0. The `braid.cron.v1` messages and
`State` format are unchanged. A cron process can resume from a state
saved by v0.5.0. If a singleton's saved state exceeds 32 KiB, set
`leader.Spec.MaxMessageSize` on every voter before upgrading. See
[leader's limits](https://github.com/braid-services/leader/releases/tag/v0.6.0).

Requires [proc v0.6.0](https://github.com/braid-services/proc/releases/tag/v0.6.0).
Its wire is compatible with v0.5.0, but `proc.Info` now contains a slice.
Compare individual fields and use `proc.PID` rather than `proc.Info` as a map key.

```sh
go get braid.services/cron@v0.6.0
```

### Changed

- A `Child` spec may be reused: each child has its own inspect map and
  restart state. `Start` and `Child` copy `Resume`; `OnState` gets its own snapshot.
- `Next` checks the first minute after a clock change and skips the full
  repeated interval, including rollbacks longer than twelve hours.
- Adding or enabling a job no longer backfills minutes checked before a
  clock step back, or a local minute that began before activation.
- Job names must be valid UTF-8 so they can be saved in `State`.

## v0.5.0 (2026-12-12)

For braid.services/proc v0.5.0, whose wire is new: a cluster moves to it all
at once. cron's API, `braid.cron.v1` and its `State` are v0.4.0's: a cron
process of v0.5.0 resumes from one v0.4.0 saved.

```sh
go get braid.services/cron@v0.5.0
```

### Breaking

- Requires braid.services/proc v0.5.0 and actor v0.5.0, and its tests
  leader v0.5.0. proc v0.5.0 changed the wire: a node of proc v0.5 and one of
  an earlier release refuse each other's links. Stop the cluster and start
  it again on v0.5, or start v0.5 nodes as a cluster of their own and move
  the work to it. [proc's
  notes](https://github.com/braid-services/proc/blob/v0.5.0/CHANGES.md#v050-2026-12-12)
  list what else it breaks.

## v0.4.0 (2026-12-10)

For braid.services/proc v0.4.1, whose wire is v0.4.0's: a cluster moves
to it all at once. cron's API, `braid.cron.v1` and its `State` are
v0.2.0's: a cron process of v0.4.0 resumes from one v0.2.0 saved. From
this release, cron's minor version is proc's, and there is no v0.3.

```sh
go get braid.services/cron@v0.4.0
```

### Breaking

- Requires braid.services/proc v0.4.1 and actor v0.4.0, and its tests
  leader v0.4.1. proc v0.4.0 changed the wire: a node of proc v0.4 and
  one of an earlier release refuse each other's links. Stop the cluster
  and start it again on v0.4, or start v0.4 nodes as a cluster of their
  own and move the work to it, as [proc's
  notes](https://github.com/braid-services/proc/blob/v0.4.0/CHANGES.md#v040-2026-12-10)
  say.

## v0.2.0 (2026-12-09)

For braid.services/actor v0.3.0, whose handlers take a context and the
message, and proc v0.3.0. cron's API and `braid.cron.v1` are v0.1.0's,
and so is its `State`: a cron process of v0.2.0 resumes from one v0.1.0
saved. It is a minor release because it moves an application to actor
v0.3.0.

```sh
go get braid.services/cron@v0.2.0
```

### Breaking

- Requires proc v0.3.0 and actor v0.3.0, and its tests leader v0.4.0: an
  application moves to them with it. Its own actors move as
  [actor's notes](https://github.com/braid-services/actor/blob/v0.3.0/CHANGES.md)
  say, and its singletons, if it uses leader, as
  [leader's](https://github.com/braid-services/leader/blob/v0.4.0/CHANGES.md)
  do.

### Fixed

- The docs: `from`, who asks in a `Crontab`'s methods, is `proc.Self(ctx)`
  in an actor's handler.

## v0.1.0 (2026-12-08)

The first release of `braid.services/cron`: jobs on crontab schedules, in
a braid.services/proc process the application starts, every run a process
of its own, and once in a cluster as a braid.services/leader singleton.

It is pre-1.0: a minor release may break the API or the wire, and its
notes say how to move. It requires proc v0.2.1 and actor v0.2.0. Its
tests, which run it as a leader singleton, require leader v0.2.0, and it
runs as one on leader v0.3.0 as well.

```sh
go get braid.services/cron@v0.1.0
```

[pkg.go.dev/braid.services/cron](https://pkg.go.dev/braid.services/cron)
has the API, [docs/DESIGN.md](docs/DESIGN.md) why each part is as it is,
and [docs/INVARIANTS.md](docs/INVARIANTS.md) what the package promises.

### Moving from floatdrop/grpcproc v0.17.0

The package is `github.com/floatdrop/grpcproc/cron` at v0.17.0, ported:
the API is the same, and what changed is what a review of the port found.
To move:

- **Imports.** Import `braid.services/cron` for
  `github.com/floatdrop/grpcproc/cron`,
  `braid.services/cron/proto/braid/cron/v1` for its `cronv1`, and
  braid.services/proc and braid.services/actor for grpcproc and its
  actor.
- **The wire.** Cron processes speak `braid.cron.v1`, not
  `grpcproc.cron.v1`. A `State` saved by v0.17.0 has the same field:
  `&cronv1.State{LastRun: old.GetLastRun()}` resumes from it.
- **No `grpcprocctl cron`.** The inspect map shows each job as before.
  To enable, disable or remove a job from outside, call the cron process
  with a `braid.cron.v1.Control` through braid.services/inspect's
  Inspector, whose `Call` takes any message.
- **As a leader's singleton**, braid.services/leader's `Lease.Save`
  returns an error, so `OnState` wraps it:
  `OnState: func(s *cronv1.State) { _ = l.Save(s) }`.

### Fixed

- A reply to a caller on another node goes from a goroutine of its own.
  proc's `Msg.Reply` waits for the dial to a node with no link from this
  one yet, and on the cron process's goroutine that held up the minute's
  runs; in v0.17.0 a `DisableJob` from a node the cron process had no
  link to could delay or skip them.
- A run's `Timeout` is told on time when the wall clock steps back. In
  v0.17.0 the process waited for the earlier of the next minute and the
  run's deadline, compared on the wall clock, so a step back of an hour
  held the `Timeout` back an hour.
- A clock stepped back and then put right is read again within a minute.
  In v0.17.0 the process slept until the wall clock came back to the
  minute it had last checked, by the clock as it was stepped, and missed
  the runs due once it was put right.
- A removed job's runs are still bounded by their `Timeout`, and a job
  added again under its name counts them as its own: its `Overlap` sees
  them, and its `OnFailure` hears how they end. In v0.17.0 they went on
  with no `Timeout`, and a `Forbid` job added again started beside them.
- `AddJob` is refused to a caller of another incarnation of the cron
  process's node, not only of another node: its id names a job of another
  OS process.
- `Next` looks 41 years ahead, not 10: February 29 on a given weekday,
  as `0 0 * 2 MON#5` names, comes as seldom as every 40 years, and a job
  on such a spec never ran.
- A run that cannot start, as when its node stops, is not reported come
  due in the `State`, so a successor starts it late within its
  `StartingDeadline`. In v0.17.0 the next leader resumed past it.
- A `StartingDeadline` near the longest `time.Duration` catches up; in
  v0.17.0 it overflowed, and its job never ran. A job resumed from long
  ago finds the run it owes in a few calls of `Next`, not one for each
  minute it missed, which held the cron process up.
- A `StartingDeadline` counts from the minute a run was due to the minute
  it starts in: in v0.17.0 a run a minute late started under any
  deadline, a second's included.
- The docs: an `AddJob` that fails with its ctx may have added the job.
  The inspect map's `failed:` is why the job's last run to end failed;
  with `Allow`, a run that ends well after a later one failed clears it.
- The docs: `OnState` is told whenever a job's run comes due, a run
  Overlap `Forbid` skips included, so a successor does not start that
  run either; v0.17.0's said whenever a run starts.
