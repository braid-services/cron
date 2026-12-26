// Package cron runs jobs on schedules written in crontab syntax, from a
// braid.services/proc process the application starts:
//
//	c, err := cron.Start(node, cron.Spec{Jobs: []cron.Job{{
//		Name:     "nightly-report",
//		Spec:     "10 3 * * *",
//		Location: berlin,
//		Action:   cron.Send(reporter, func(r cron.Run) *reportpb.Make { return &reportpb.Make{Day: r.Time.Format(time.DateOnly)} }),
//	}}}, proc.WithName("cron"))
//
// The process checks the time at the start of every minute, and starts the
// jobs due then. Every run is a process of its own, linked to the cron
// process, so its exit reason is its result, one that is still going
// when the next is due can be left alone, skipped or replaced (Overlap),
// one that takes too long is told to exit (Timeout), and every run shows up
// among the node's processes, labelled "cron:" and its job's name.
//
// A job's Spec is read in its own Location, UTC unless set. A minute that
// clocks skip when they go forward does not exist, so nothing due then
// runs; one they repeat when they go back runs the first time only.
//
// A run missed while the process was not running is skipped, unless its job
// has a StartingDeadline; the process reports each job's last run as a
// State (OnState), and one started from it (Resume) owes what was missed
// since. RunJob starts a run of a job at once, whatever its schedule.
//
// Only this node's jobs are its: every node that starts a cron process runs
// its jobs. For a job that runs once in the cluster, run the cron process
// as a braid.services/leader singleton, which resumes on the next leader
// from the State the last one saved. That is once, not exactly once: a run
// whose State had not reached a majority of the voters when its leader
// fell may start again on the next leader. An action that must not repeat
// keys its effect on Run.Time, or fences with the lease's term.
//
// A Crontab, the cron process's address, adds a job from the process's
// node, and runs, enables, disables or removes one from any node, as a
// console can through braid.services/inspect, calling the process with a
// braid.cron.v1.Control. The process's inspect map lists its jobs.
package cron
