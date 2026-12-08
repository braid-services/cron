# Plan: braid.services/cron

The cron package of floatdrop/grpcproc, ported to braid.services/proc:
jobs on crontab schedules, in a process the application starts, every run
a process of its own. The source is grpcproc's `cron` at v0.17.0: 935
lines, 938 of tests (21 tests, a fuzz target and an example), and 34 lines
of proto, `grpcproc.cron.v1`. grpcproc is frozen: no fixes land there.

The port keeps the design, which grpcproc's DESIGN.md argues: a process,
not a service of the node; every run a process, whose exit reason is its
result; the wall clock, once a minute, in each job's own zone; a missed
run skipped unless its job has a starting deadline; a State to resume
from, which is how a job runs once in a cluster, as a leader's singleton.
It changes what proc changed under it, and fixes what reading it finds.

This file lives at the repository's root until v0.1.0 is tagged, then is
deleted; git keeps it.

## Status

Drafted 2026-12-08; Q1 settled as D11. Phase 0 is done (2026-12-08): CI
runs on the empty module, and `braid.services/cron` resolves with
`GOPROXY=direct`. Phase 1 is done (2026-12-08): the port, grpcproc's
tests and the port's own, coverage at 100%, and the fixes found reading it
against proc and in review, each with a test that fails without it
(`CHANGES.md`). Phase 2 is done (2026-12-08): the fuzzers, which ran
the nightly clean, 45 minutes each; the 27 bugs put back, each caught by
a test and the 20 a fuzzer reaches found by one; `docs/INVARIANTS.md`;
and both mutation passes, every survivor killed by a test or marked
equivalent. Phase 3 is done (2026-12-08): the README, the package doc and
`docs/DESIGN.md`, each claim checked against the code, and the site's
Schedules page, whose tests run a job across New York's clocks going back
and a singleton across a change of leader; it goes live when the site is
pushed. Phase 4 is next.

## Decisions

| # | Decision | Consequence |
|---|---|---|
| D1 | Module `braid.services/cron`, package `cron` at its root. The repository is github.com/braid-services/cron, MIT, and braid.services serves the import path | The site's `src/modules.ts` lists the module, as a prerelease until v0.1.0, `src/content/strands.ts` no longer does, and `wrangler.jsonc` routes it, as groups' change to the site did |
| D2 | The design carries over. `Start`, or `Child` under a supervisor, spawns the cron process. A run is spawned with `SpawnMonitor` and `LinkParent`, labelled `cron:<job>`, and its `Action` is `Send`, `Call`, `Func` or a process function. The process checks the wall clock at the start of every minute. A job's `Spec` is read in its `Location`, UTC when nil; a minute clocks skip does not exist, and one they repeat runs the first time only. `Overlap` (`Allow`, `Forbid`, `Replace`), `Timeout` and `Run.Deadline`, `StartingDeadline`, `OnFailure`, and a `State` with `Resume` and `OnState` work as before. Schedules keep Vixie's day rule, Quartz's `L`, `5L` and `5#2`, and the macros. A `Crontab` adds a job from its own node, and enables, disables or removes one from any. The inspect map lists each job | grpcproc's README and its DESIGN section are Phase 1's checklist. Its 21 tests and `FuzzParse` carry over |
| D3 | The wire is fresh: `braid.cron.v1`, with `Control` and `State` as `grpcproc.cron.v1` has them. Nothing of grpcproc's speaks it | `CHANGES.md` says how to move from grpcproc's cron, a saved `State` included |
| D4 | Dependencies: the standard library, braid.services/proc, braid.services/actor (`Child` returns an `actor.ChildSpec`) and protobuf. For the tests: proc's `proctest`, `time/tzdata`, and braid.services/leader, for a test of the composition the README leads with | What cron needs of proc or actor is changed there, not worked around here. cron does not import leader, nor leader cron |
| D5 | Adapted to proc's API: <br>• `Caller`, `Addr`, `ExitError` and `Down` are proc's; `Node().Name()` is `Node().ID().Name` <br>• `ErrNoJob` and `ErrJobExists` reach a caller as a `*proc.RemoteError`, which is the sentinel to `errors.Is` by its text <br>• a reply to a caller on another node goes from a goroutine of its own: `Msg.Reply` waits for the dial to a node with no link yet, which on the cron process's goroutine would hold up the minute. A fix of grpcproc's (`CHANGES.md`) | No proc change for these |
| D6 | No `grpcprocctl cron`: braidctl is off the roadmap. The inspect map shows each job as before: its spec and zone, next and last run, runs going, the last failure. The Inspector's `Call` reaches a cron process with a `braid.cron.v1.Control`, so a console enables, disables and removes jobs with nothing of cron's own. An `add` that way finds no job, as any `add` not made by `AddJob` does | The README shows a job disabled through the Inspector |
| D7 | Verified on its own, as pubsub and groups are. A test per behaviour. `FuzzParse`, carried over. `FuzzNext`: `Next` against a walk minute by minute that matches each field on its own. `FuzzCron`: bytes read as operations on a node in a synctest bubble, where time passes, the wall clock steps (D8), runs succeed, fail, panic or hang, jobs are added, enabled, disabled and removed, and the cron process restarts from its last `State`. Its checker works out from the `Schedule` alone which runs were owed, and checks the runs that started, how each ended, what `OnFailure` heard and what `State` said. `docs/INVARIANTS.md` with **Guards** and the proc invariants each promise **Builds on**; coverage at 100%; mutation testing in two passes; bugs put back (`scripts/bugs.sh`) | No `spec/`: the walk is the schedule's model, the checker the process's. A model comes if a bug put back escapes both |
| D8 | The cron process reads the wall clock through an unexported function, which `export_test.go` offsets. A test steps the clock back or forward inside a synctest bubble, whose timers keep their own time, as the monotonic clock does when the wall clock steps | No exported clock. grpcproc's tests never stepped the clock, so its claims about steps were untested |
| D9 | `AddJob` keeps grpcproc's handover: the job's Go functions wait in a table of the package's under an id, which `Control.add` names, and the cron process takes them from it. Only a caller on its own node can add a job | `add` means nothing on another node, and the wire says so |
| D10 | The first tag is v0.1.0, requiring proc v0.2.1 and actor v0.2.0 | Never tag a version not meant to exist, as the proxy keeps it |
| D11 | Once in a cluster is as a leader's singleton, and a run may start twice around a change of leader. `OnState` does not block, and `Lease.Save` fits it, which does not wait: a run whose `State` had not reached a majority when its leader fell may start again on the next leader, and a deposed leader's cron process goes on until its quorum check fails, as leader's README says. v0.1.0 has no `Commit`, a hook the cron process would call before a minute's runs and `Lease.Checkpoint` would fit, so that a deposed leader cannot start a run and a successor resumes from every run started, at the price of a wait for a majority each minute with runs, and of a run lost when its leader falls after the commit | The README says a run may repeat around a change of leader, and that an action which must not keys its effect on `Run.Time` or fences with `Lease.Term`. `Commit` comes after |

## Open questions

A question goes here with its default until decided and the phase that
settles it, and moves to the decisions once settled.

None is open.

## Phase 0: bootstrap

1. The public GitHub repository `braid-services/cron`.
2. `go.mod`: `module braid.services/cron`, `go 1.27.1`; `doc.go`, the
   package clause and its doc.
3. `LICENSE` (MIT), pubsub's `.golangci.yml`, a README that points here.
4. `CLAUDE.md`: pubsub's working rules, with D2's design and D7.
5. CI: gofmt, vet, lint, tests, `buf lint` and stale generated code.
6. braid.services serves `braid.services/cron` (D1).

Done when CI runs on the empty module, and
`GOPROXY=direct go list -m braid.services/cron@main` resolves from a
module outside the repository.

## Phase 1: the port

- The wire, `braid.cron.v1` (D3).
- The schedule, as it is: `Parse`, `Schedule` and `Next`.
- The process, adapted (D5): `Start`, `Child`, `Named`, the `Crontab`'s
  `AddJob`, `RemoveJob`, `EnableJob` and `DisableJob`, the actions, the
  inspect map, and the clock (D8).
- grpcproc's 21 tests, on `synctest`, and `FuzzParse` with its corpus.
- cron.go and spec.go read against grpcproc's README and DESIGN, claim by
  claim. Each finding is fixed, with a test, and listed in `CHANGES.md`.

Done when every behaviour of the original that D2 keeps has a test,
coverage is 100% in CI, and:
- a job at 01:30 in New York runs once on the day clocks go back, and a
  job at 02:30 does not run on the day they go forward;
- a clock stepped back an hour runs no minute twice, and one stepped
  forward skips the minutes between, but for the latest within its job's
  `StartingDeadline`;
- in a two-node `proctest` cluster, a run on one node calls a process on
  the other, and a job disabled from the other node stops;
- in a three-node cluster, a cron process run as a leader's singleton
  (D4) keeps its jobs' schedules when its leader is partitioned away, and
  the next leader starts a run its predecessor missed once, within its
  job's `StartingDeadline`.

## Phase 2: verification

D7's `FuzzNext` and `FuzzCron` in CI's corpus, and nightly.
`scripts/bugs.sh` puts each bug back in turn, and a test or a fuzzer must
find it:
- `startMinute`: a job runs in the minute its process starts, though
  nothing it resumed owes the run;
- `catchUpEvery`: a job with a `StartingDeadline` starts every run it
  missed, not the latest only;
- `pastDeadline`: a missed run starts after its `StartingDeadline`;
- `resumeAgain`: a resumed job runs again the minute its `State` names;
- `stepBack`: a clock stepped back runs a minute twice;
- `repeatTwice`: a minute that clocks repeat runs twice;
- `bothDays`: a day must match both day fields when both are restricted;
- `nthWeek`: `5#2` names the month's third Friday;
- `forbidAllows`: `Forbid` starts a run beside the previous one;
- `replaceKeeps`: `Replace` leaves the previous run going;
- `noTimeout`: a run past its `Timeout` is not told to exit;
- `enableCatchesUp`: `EnableJob` starts a run missed while the job was
  disabled;
- and one for each fix of the port (`CHANGES.md`), so that none comes
  back: `minuteLate`, `deadlineOverflows`, `utcMinute`, `uncappedWait`,
  `shortSearch`, `wallTimeout`, `lostTimeout`, `spawnFailCounts`,
  `replyInline`; and `unlinked`, `failsNormal`, `forbidForgets`,
  `addReplaces`, `addAnywhere`, `disableNothing` for what the list above
  leaves unbroken. AddJob refused to another incarnation of
  its node is not among them: within one binary a PID of the node's own
  name is routed to the node itself, so no test reaches it.

`docs/INVARIANTS.md` and `scripts/invariants.sh`; mutation testing weekly.

Done when the fuzzers run a night clean, every bug is caught, and neither
mutation pass leaves a survivor unexplained.

## Phase 3: documentation

- The README: schedules, zones and clock changes, runs and their actions,
  overlap and timeouts, missed runs and resuming, a job once in a cluster
  as a leader's singleton and what that promises (D11), changing jobs, and
  from a console through the Inspector (D6).
- The package doc.
- `docs/DESIGN.md`, from grpcproc's section, with D5, D6 and D8.
- The site's page for the module, `src/docs/schedules.md`, linked from
  `singletons.md`.

Done when each claim of the README, the package doc and `docs/DESIGN.md`
has been checked against the code.

## Phase 4: release v0.1.0

`RELEASING.md`, as pubsub's, with the nightly fuzz and the bugs put back
among the slow checks. `CHANGES.md` for v0.1.0: how to move from
grpcproc's `cron`. v0.1.0 is tagged when no question is left open, every
check passes on the commit tagged, and what cites this file stands without
it, since it is deleted at the tag.

The site's prerelease note goes.

## After

- `Commit`, for a run at most once across leaders (D11).
- A job's `Disabled` kept in `State`, so that a job disabled from a
  console stays disabled when its cron process restarts or its leader
  changes. A restart starts again from its `Spec`'s jobs.
