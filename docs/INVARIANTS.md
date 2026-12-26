# Invariants

What `cron` promises, a section each, as the code keeps it now. Each says
where the code keeps the promise, the invariants of
[proc](https://github.com/braid-services/proc/blob/main/docs/INVARIANTS.md)
it **Builds on**, and which tests fail when it does not: every test named
under **Guards** failed when the invariant was broken on purpose (the edit
is under **Broken on purpose**), and says so in the line above its func
(`// Guards I07.`). **FuzzNext** and **FuzzCron** name the promise their
checkers report broken, `"Name: how"`. `scripts/invariants.sh` fails CI
when no test guards an invariant, a guard names none, two sections share
an ID, or a section's **Guards** item differs from the tests marked for
it.

IDs are stable: an invariant that goes keeps its number retired, and a new
one takes the next.

Each break is run with `go test -race` and undone. A break named in
`scripts/bugs.sh` is put back by it, and a fuzzer must find it too,
unless no fuzzer reaches it:
its time, its build included, is a run of `scripts/bugs.sh fuzz` on 14
CPUs shared with other work, each bug fuzzed from the repository's corpus
alone. The fuzzer's runs are random: a time is one run's.

- [I01](#i01-a-schedule-names-the-minutes-its-spec-does): A schedule names the minutes its spec does
- [I02](#i02-a-job-runs-each-minute-it-owes-from-the-minute-after-it-is-added-enabled-or-last-ran): A job runs each minute it owes, from the minute after it is added, enabled or last ran
- [I03](#i03-a-clock-stepped-back-runs-nothing-again-and-is-read-again-within-a-minute): A clock stepped back runs nothing again, and is read again within a minute
- [I04](#i04-a-missed-run-starts-late-once-only-within-its-startingdeadline): A missed run starts late, once, only within its StartingDeadline
- [I05](#i05-forbid-skips-a-run-while-one-goes-replace-ends-the-one-going): Forbid skips a run while one goes; Replace ends the one going
- [I06](#i06-a-run-past-its-timeout-is-told-to-exit-by-time-elapsed): A run past its Timeout is told to exit, by time elapsed
- [I07](#i07-every-run-ends-with-its-cron-process): Every run ends with its cron process
- [I08](#i08-onfailure-hears-every-run-that-fails-and-no-other): OnFailure hears every run that fails, and no other
- [I09](#i09-the-state-names-each-jobs-last-run-come-due): The State names each job's last run come due
- [I10](#i10-the-cron-process-waits-on-nothing-but-its-mailbox-and-the-clock): The cron process waits on nothing but its mailbox and the clock
- [I11](#i11-a-control-is-answered-with-what-it-did): A Control is answered with what it did
- [I12](#i12-runjob-starts-the-jobs-run-of-the-minute-as-its-overlap-lets-it): RunJob starts the job's run of the minute, as its Overlap lets it

## I01 A schedule names the minutes its spec does

`Parse` reads the specs its doc names and refuses the rest, and `Next(t)`
is the first minute after `t`, on `t`'s zone's clock, that the spec names:
by Vixie's day rule, with `L`, `5L` and `5#2`. A minute clocks skip does
not exist; one they repeat is named the first time only. No match is
further than 40 years from the last.

- **Enforced by:** `parse`, `parseItem`; `Next` walks the wall clock's
  minutes, `advance` stops at zone changes, `dayMatches`, `repeated`; `maxYears`
- **Builds on:** nothing of proc's
- **Guards:** TestClockChanges, TestNext, TestNextAcrossClockChanges,
  FuzzNext
- **FuzzNext:** Next
- **Broken on purpose:** `repeatTwice`, a repeated minute named twice:
  TestClockChanges, TestNextAcrossClockChanges, the package's example;
  FuzzNext (Next, 3 s). `skipChange`, a jump past a clock change:
  TestClockChanges, TestNextAcrossClockChanges; FuzzNext (Next).
  `bothDays`, both day fields always required:
  TestNext; FuzzNext (Next, 2 s). `nthWeek`, `5#2` the third Friday:
  TestNext; FuzzNext (Next, 3 s). `shortSearch`, ten years ahead only: TestNext; no fuzzer, whose
  walk is forty days.

## I02 A job runs each minute it owes, from the minute after it is added, enabled or last ran

A job's run starts for each minute its schedule names that it owes: after
the minute it was added or enabled, and after the minute of its last run,
a resumed one included. None starts in the minute a process starts unless
a `State` it resumed owes it, and none for a minute owed while the job was
disabled.

- **Enforced by:** `due` counts from `later(j.last, j.since)`; `fresh` and
  `EnableJob` set `since` to the activation instant, no earlier than the
  last minute checked (`control`); a job resumed takes its
  `last` from the `State` and no `since` (`run`)
- **Builds on:** nothing of proc's
- **Guards:** TestActivationAfterClockStep, TestActivationInLocalMinute,
  TestChild, TestEnableOwesNothingMissed,
  TestFirstRunIsTheMinuteAfterStart, TestResumeMidMinute,
  TestRunJobNotBeforeActivation, TestStartingDeadline, FuzzCron
- **FuzzCron:** Runs
- **Broken on purpose:** `startMinute`, a job owed the minute its process
  starts: TestFirstRunIsTheMinuteAfterStart, TestResumeMidMinute,
  TestChild among 18 tests; FuzzCron (Runs, 5 s).
  `resumeAgain`, a resumed job owed its last run again: TestChild,
  TestRunJobAfterClockStep, TestStartingDeadline; FuzzCron (Runs, 2 s).
  `enableCatchesUp`, an enabled job owed what it missed:
  TestEnableOwesNothingMissed; FuzzCron (Runs, 3 s). `utcActivation`,
  activation rounded down to a UTC minute: TestActivationInLocalMinute;
  FuzzCron (Runs). `reopenMinute`, activation before the last minute
  checked: TestActivationAfterClockStep; FuzzCron (Runs).

## I03 A clock stepped back runs nothing again, and is read again within a minute

Once the wall clock steps back, nothing runs on its schedule until it is
past the last minute checked again, not even a job added meanwhile. Either
way it steps, the process reads it again within a minute.

- **Enforced by:** `loop` ticks, and `RunJob` starts a run missed, only once
  the clock is past `checked` and a minute (`overdue`); `wait` is a minute at
  most; `control` takes `since`, for a job added or enabled, no earlier than
  `checked`
- **Builds on:** nothing of proc's
- **Guards:** TestActivationAfterClockStep, TestClockSteppedBack,
  TestClockSteppedBackPutRight, TestRunJobStartsNothingNotOwed, FuzzCron
- **FuzzCron:** Runs
- **Broken on purpose:** `stepBack`, a tick whenever the minute changes:
  TestClockSteppedBack; FuzzCron (Runs, 3 s). `runReopens`, a run missed
  started by `RunJob` for a minute checked already:
  TestRunJobStartsNothingNotOwed; FuzzCron (Runs, 2 s). `reopenMinute`, as in
  I02: TestActivationAfterClockStep; FuzzCron (Runs). `uncappedWait`, a wait
  until the minute after `checked`: TestClockSteppedBackPutRight; FuzzCron
  (Runs, 2 s).

## I04 A missed run starts late, once, only within its StartingDeadline

A run missed, by a process that was not running, was held up, or read a
clock stepped forward, is skipped, unless its job has a
`StartingDeadline`: then the latest one missed starts, once, if the minute
it starts in is within the deadline of the minute it was due, on the
job's clock. A deadline however long finds it.

- **Enforced by:** `due`: the minute now is in on the job's clock, less
  the deadline, bounds the search. From the first minute owed, halve the
  remaining span to find the latest
- **Builds on:** nothing of proc's
- **Guards:** TestClockSteppedForward, TestLongestStartingDeadline,
  TestStartingDeadline, TestStartingDeadlineEdge,
  TestZoneOffsetPartMinute, FuzzCron
- **FuzzCron:** Runs
- **Broken on purpose:** `catchUpEvery`, the earliest run missed first:
  TestClockSteppedForward, TestLongestStartingDeadline,
  TestStartingDeadline; FuzzCron (Runs, 2 s). `pastDeadline`, twice the
  deadline: TestLongestStartingDeadline, TestStartingDeadline,
  TestStartingDeadlineEdge; FuzzCron (Runs, 2 s). `minuteLate`, a minute
  more than the deadline: TestStartingDeadlineEdge; FuzzCron (Runs, 3 s).
  `deadlineOverflows`: TestLongestStartingDeadline,
  TestStartingDeadlineEdge; no fuzzer, whose deadlines are short.
  `utcMinute`, lateness counted on UTC's clock: TestZoneOffsetPartMinute;
  FuzzCron (Runs).

## I05 Forbid skips a run while one goes; Replace ends the one going

A run due while one of its job goes starts beside it (`Allow`), is skipped
(`Forbid`), or starts once the one going is told to exit with reason
`replaced` (`Replace`). A run going is one of the job's name, a removed
job's and one that `RunJob` started included.

- **Enforced by:** `start` takes the first of `going` for `Forbid`, all of
  them for `Replace`, none for `Allow`
- **Builds on:** proc's I21 (a monitor fires once, when it is due)
- **Guards:** TestAJobAddedAgainHasItsRuns, TestOverlap,
  TestOverlapWithSeveralRuns, FuzzCron
- **FuzzCron:** Runs, Ends
- **Broken on purpose:** `forbidAllows`, `Forbid` starting the run:
  TestAJobAddedAgainHasItsRuns, TestOverlap, TestOverlapWithSeveralRuns,
  TestStateCountsASkippedRun; FuzzCron (Runs, 2 s). `replaceKeeps`, no
  `Exit`: TestOverlap, TestOverlapWithSeveralRuns; FuzzCron (Ends, 3 s).
  Both fail TestRunJob too.

## I06 A run past its Timeout is told to exit, by time elapsed

A run is told to exit, with reason `timeout`, once its job's `Timeout`
has elapsed since it started, whatever the wall clock did meanwhile and
whether its job was removed or not; a run whose context ends at its
`Deadline` ends with `timeout` too.

- **Enforced by:** `start` sets the deadline by `time.Now`; `expire` and
  `wait` measure it with `time.Until`; `expire` looks at every run
- **Builds on:** nothing of proc's
- **Guards:** TestARunToldToExitMayTakeItsTime, TestRemoveLeavesRunsGoing,
  TestRunEndsPastItsDeadline, TestTimeout, TestTimeoutAcrossClockSteps,
  FuzzCron
- **FuzzCron:** Ends
- **Broken on purpose:** `noTimeout`, no `Exit`: TestTimeout,
  TestTimeoutAcrossClockSteps, TestRemoveLeavesRunsGoing,
  TestAJobAddedAgainHasItsRuns; FuzzCron (Ends, 3 s). `wallTimeout`, the
  deadline measured on the wall clock: TestTimeoutAcrossClockSteps;
  FuzzCron (OnFailure, 2 s). `lostTimeout`, a removed job's runs let be:
  TestRemoveLeavesRunsGoing, TestAJobAddedAgainHasItsRuns; FuzzCron (Ends,
  3 s). A run ending by its `Deadline` before it is told to, with no
  `timeout`: nothing failed, and TestRunEndsPastItsDeadline, given one,
  fails. `expire` telling a run again and again: nothing failed;
  TestARunToldToExitMayTakeItsTime, written for it, hangs, as the cron
  process spins.

## I07 Every run ends with its cron process

A run is linked to its cron process: when the cron process ends, its runs
end, with its reason.

- **Enforced by:** `start` spawns with `proc.LinkParent()`
- **Builds on:** proc's I31 (a link fires once, when it is due)
- **Guards:** TestRunsEndWithTheCronProcess, FuzzCron
- **FuzzCron:** Ends
- **Broken on purpose:** `unlinked`: TestRunsEndWithTheCronProcess, which
  then waits for good, ending the package's tests before FuzzCron runs;
  FuzzCron alone (Ends, 3 s).

## I08 OnFailure hears every run that fails, and no other

`OnFailure` hears, once, every run of its job that ends with a reason
other than `normal`, with that reason, and none that ends normally. A run
of a removed job is told to the job added again under its name, if there
is one, and otherwise to no one.

- **Enforced by:** `ended`, on the run's `Down`; `failed`
- **Builds on:** proc's I21 (a monitor fires once, when it is due)
- **Guards:** TestFailures, FuzzCron
- **FuzzCron:** OnFailure
- **Broken on purpose:** `failsNormal`, a normal end reported: TestFailures
  among five tests; FuzzCron (OnFailure, 2 s).

## I09 The State names each job's last run come due

The `State` reported to `OnState`, whenever a run comes due, names for
each job the minute of its last run that came due: one that started, by
the schedule or `RunJob`, or one `Forbid` skipped. A run that could not
start did not come due. Each supervised child keeps its own restart state
and inspect map; neither the caller nor `OnState` can change what it
resumes.

- **Enforced by:** `start` sets `j.last` once the run is spawned, and
  `launch` when it was skipped; `tick` reports when either was, and `control`
  when `RunJob` had one started; `Child` uses `actor.ChildInstance` (actor I26),
  `build` copies `Resume` and `report` copies for `OnState`
- **Builds on:** nothing of proc's
- **Guards:** TestChild, TestChildInstances, TestRunDueWhileTheNodeStops,
  TestStateCountsASkippedRun, FuzzCron
- **FuzzCron:** State
- **Broken on purpose:** `forbidForgets`, a skipped run not counted:
  TestStateCountsASkippedRun, TestOverlap, TestAJobAddedAgainHasItsRuns,
  TestRunJob; FuzzCron (State, 2 s).
  `spawnFailCounts`, a run that could not start counted:
  TestRunDueWhileTheNodeStops; no fuzzer, whose node does not stop.
  Share the process across children: TestChildInstances. Pass `Resume` or
  the reported state by reference: TestChild.

## I10 The cron process waits on nothing but its mailbox and the clock

The cron process calls no one, and answers a caller on another node from a
goroutine of its own: `Msg.Reply` waits for the dial to a node it has no
link to yet, which would hold up the minute.

- **Enforced by:** `loop` replies inline to a caller of its own node
  only (`local`)
- **Builds on:** proc's I12 (dispatch never waits for a dial), which
  `Msg.Reply` does not promise
- **Guards:** TestReplyDoesNotHoldTheMinute
- **Broken on purpose:** `replyInline`, every reply inline:
  TestReplyDoesNotHoldTheMinute; no fuzzer, whose cron process has one
  node.

## I11 A Control is answered with what it did

A `Control` that names a job the process does not have fails with
`ErrNoJob`, an `add` of a name taken with `ErrJobExists`, a `run` of a job
that `Forbid` keeps from starting with `ErrRunning`, and an `add` from
another node, or of a job `AddJob` did not hand over, or a `run` that
could not start, fails too; the rest succeed, enabling a job enabled or
disabling one disabled included.

- **Enforced by:** `control`; `local`
- **Builds on:** proc's I30 (a call is answered once, with its own
  answer), I36 (an unanswered call fails with the sentinel)
- **Guards:** TestAddJobOnlyFromItsNode, TestControl, FuzzCron
- **FuzzCron:** Control
- **Broken on purpose:** `addReplaces`, a taken name added again:
  TestControl; no fuzzer, which adds only a job it removed.
  `addAnywhere`: TestAddJobOnlyFromItsNode; no fuzzer, whose cron process
  has one node. `disableNothing`, a missing job disabled without an error:
  TestControl; FuzzCron (Control, 17 s, by fuzzing past the corpus).

## I12 RunJob starts the job's run of the minute, as its Overlap lets it

`RunJob` starts a run at once, whatever the job's schedule and whether it is
disabled or not, under its `Overlap` and `Timeout`, and answers while the run
goes. The run's `Time` is the minute then on the job's clock, but never before
the job's last run, or its activation as I02 has it. It is then the job's last
run: the `State` names it, and none of the schedule in that minute starts
beside it or after it. The latest run the job owes by then, if it is of a
minute before, starts first, and is not lost to it. With `Forbid`, while a run
of the job goes, that one included, it is `ErrRunning`: no run is started, and
it leaves the `State` as it was, as when the run cannot start.

- **Enforced by:** `control` has `launch` start the run that `due` finds, of a
  minute yet to be checked (`overdue`) and before `minute`, for a job not
  disabled; it then takes the latest of `minute`, the job's last run and the
  minute of its `since`; `start`, the schedule's too, sets `j.last` once the
  run is spawned, and nothing if it is not; `control` reports the `State` then
- **Builds on:** proc's I21 (a monitor fires once, when it is due), I31 (a
  link fires once, when it is due)
- **Guards:** TestRunJob, TestRunJobAfterClockJump, TestRunJobAfterClockStep,
  TestRunJobDisabledOrGone, TestRunJobFromAnotherNode,
  TestRunJobIsTheMinutesRun, TestRunJobNotBeforeActivation,
  TestRunJobStandsForTheMinutesRun, TestRunJobStartsNothingNotOwed,
  TestRunJobStartsWhatIsOwedFirst, TestRunJobTimeout,
  TestRunJobWhileTheNodeStops, FuzzCron
- **FuzzCron:** Runs, State, Control
- **Broken on purpose:** `runForgotten`, not the job's last run:
  TestRunJobIsTheMinutesRun among seven and the package's example; FuzzCron
  (State, 2 s). `runUnreported`, no `State` reported: the same; FuzzCron
  (State, 2 s). `runGoesBack`, a `Time` before the job's last run:
  TestRunJobAfterClockStep; FuzzCron (Runs, 2 s). `runBeforeActivation`, one
  before the job was added or enabled: TestRunJobNotBeforeActivation,
  TestRunJobAfterClockStep; FuzzCron (Runs, 1 s). `runInCheckedMinute`, a
  `Time` no earlier than the last minute checked: TestRunJobAfterClockJump,
  TestRunJobStartsNothingNotOwed; FuzzCron (Runs, 2 s). `runTakesPlace`, a run
  owed lost to it: TestRunJobStartsWhatIsOwedFirst; FuzzCron (Runs, 2 s).
  `runBesideDue`, the schedule's run of the minute started beside it:
  TestRunJobStandsForTheMinutesRun; FuzzCron (OnFailure, 2 s).
  `disabledOwes`, a run that a disabled job missed started:
  TestRunJobStartsNothingNotOwed; FuzzCron (Runs, 2 s). `runReopens`, as in
  I03. `runInUTCMinute`, a `Time` by UTC's minutes: TestRunJobIsTheMinutesRun
  among six; FuzzCron (Runs, 2 s). `runNotDisabled`, a disabled job refused:
  TestRunJobDisabledOrGone, TestRunJobStartsNothingNotOwed; FuzzCron (Control, 2 s). `refusedCounts`, a run refused counted as come
  due: TestRunJob; FuzzCron (State, 2 s). `runNotStarted`, a run that could
  not start answered as one that did: TestRunJobWhileTheNodeStops; no fuzzer,
  whose node does not stop. `forbidAllows`, as in I05: TestRunJob,
  TestRunJobFromAnotherNode. `noTimeout`, as in I06: TestRunJobTimeout.

## What this map leaves open

- An `add` from another incarnation of the cron process's node is refused
  (`local` compares incarnations), but no test reaches it: within one
  binary a PID of the node's own name is routed to the node itself.
- A job removed and added again is a new one to the `State`, which does not
  name what ran before until the job runs. A process restarted on a clock
  stepped back may start one of those minutes again, and no test asks for it
  (DESIGN's "Changing jobs").
- A run once in a cluster is not at most once: around a change of leader
  it may start twice (the README's "Once in a cluster").
- FuzzCron runs one node with fixed offsets, without a supervisor. Tests
  cover the cron process across zone changes, under a supervisor, on
  multiple nodes and on a node that stops.
