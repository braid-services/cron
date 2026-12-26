#!/usr/bin/env bash
# Puts each bug listed below back, one at a time, with go test -overlay, and
# checks that it is caught. The tree is not touched. It exits 0 only when
# every bug is caught.
#
#   scripts/bugs.sh             each bug: the package's tests fail, and
#                               which did
#   scripts/bugs.sh fuzz [time] each bug a fuzzer must catch: it breaks the
#                               promise the bug must break, in one of 20
#                               replays of the tracked corpus, or else,
#                               when they all pass, by fuzzing within time
#                               (default 10m), in a copy of the tree whose
#                               corpus passes 20 replays, each bug from the
#                               tracked corpus alone
#   scripts/bugs.sh list [fuzz] the names of the bugs; with fuzz, of
#                               those a fuzzer must catch
#
# BUGS, a comma-separated list of names, puts only those back.
set -uo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
mode=${1:-tests}
fuzztime=${2:-10m}
listed=${2:-} # list fuzz: the bugs a fuzzer must catch
case $mode in
tests | fuzz | list) ;;
*)
  echo "usage: scripts/bugs.sh [tests | fuzz [time] | list [fuzz]]" >&2
  exit 2
  ;;
esac
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
failures=0

fail() {
  echo "FAIL $*"
  failures=$((failures + 1))
}

# corpus resets the copy's fuzz corpus to the files git tracks.
corpus() {
  rm -rf "$tree/testdata/fuzz" "$GOCACHE/fuzz"
  git -C "$root" ls-files -z testdata/fuzz | (cd "$root" && xargs -0 -I{} rsync -R {} "$tree/")
}

tree=$root
if [ "$mode" = fuzz ]; then
  tree=$tmp/tree
  rsync -a --exclude .git --exclude .claude --exclude 'go.work*' --exclude testdata/fuzz "$root/" "$tree/"
  export GOWORK=off GOCACHE=$tmp/gocache
  corpus
  if ! (cd "$tree" && go test -count=20 -run '^Fuzz(Next|Cron)$' .) >"$tmp/clean.txt" 2>&1; then
    echo "FAIL the corpus fails with no bug put back"
    tail -20 "$tmp/clean.txt"
    exit 1
  fi
fi

ran=,
# bug <name> <fuzzer> <promises> <file> <perl substitution>: the file with
# the substitution made must build, and be caught: by a test that fails,
# or with fuzz, by the fuzzer breaking one of promises, a |-separated
# list. A bug no fuzzer reaches, as one that needs two nodes, has fuzzer -.
bug() {
  local name=$1 fuzzer=$2 promises=$3 file=$tree/$4 expr=$5
  if [ "$mode" = list ]; then
    [[ $listed != fuzz || $fuzzer != - ]] || return 0
    echo "$name"
    return 0
  fi
  [[ -z ${BUGS:-} || ,$BUGS, == *,$name,* ]] || return 0
  ran=$ran$name,
  if [ "$mode" = fuzz ] && [ "$fuzzer" = - ]; then
    echo "--   $name: no fuzzer reaches it"
    return 0
  fi
  perl -0pe "$expr" "$file" >"$tmp/$name.go"
  if cmp -s "$file" "$tmp/$name.go"; then
    fail "$name: the substitution matched nothing"
    return
  fi
  printf '{"Replace": {"%s": "%s"}}' "$file" "$tmp/$name.go" >"$tmp/overlay.json"
  # A fuzzer fails with the promise it saw broken, "Name: how": FuzzCron's
  # as a quoted list, FuzzNext's alone; any other failure is not a catch.
  local caught='--- FAIL'
  [ "$mode" != fuzz ] || caught="[ \"]($promises): "
  local start=$SECONDS
  if [ "$mode" = fuzz ]; then
    corpus # nothing the last bug's fuzzing found
    # The corpus 20 times, every replay run, so that any one may break the
    # bug's promise; then the fuzzer if they all passed, as it stops at the
    # first input that fails.
    (cd "$tree" && go test -count=20 -run "^$fuzzer\$" -overlay "$tmp/overlay.json" .) >"$tmp/$name.txt" 2>&1
    if ! grep -q -- '--- FAIL\|build failed\|setup failed' "$tmp/$name.txt"; then
      (cd "$tree" && go test -run '^$' -fuzz "^$fuzzer\$" -fuzztime "$fuzztime" -overlay "$tmp/overlay.json" .) >>"$tmp/$name.txt" 2>&1
    fi
  else
    # A bug that hangs the tests is not caught: it fails no test.
    (cd "$tree" && go test -race -count=1 -timeout=5m -overlay "$tmp/overlay.json" .) >"$tmp/$name.txt" 2>&1
  fi
  if grep -qE -- "$caught" "$tmp/$name.txt"; then
    echo "ok   $name ($((SECONDS - start)) s)"
    if [ "$mode" = fuzz ]; then
      grep -m1 -oE "[ \"]($promises): ([^\"\\\\]|\\\\.){0,160}" "$tmp/$name.txt" | sed -E 's/^[ "]/       /'
    else
      sed -n 's/^--- FAIL: \([A-Za-z0-9_]*\).*/\1/p' "$tmp/$name.txt" | sort -u | paste -sd ' ' - | sed 's/^/       /'
    fi
  elif grep -q 'build failed\|setup failed' "$tmp/$name.txt"; then
    fail "$name: does not build"
    cat "$tmp/$name.txt"
  elif grep -q -- '--- FAIL' "$tmp/$name.txt"; then
    fail "$name: failed otherwise"
    grep -m5 -- 'panic\|--- FAIL\|_test.go' "$tmp/$name.txt"
  else
    fail "$name: not caught"
    tail -3 "$tmp/$name.txt"
  fi
}

cron=cron.go
spec=spec.go
# A job runs in the minute its process starts, though nothing it resumed
# owes the run.
bug startMinute FuzzCron Runs $cron 's/f := j\.fresh\(now\)/f := j.fresh(now.Add(-time.Minute))/'
# A job with a StartingDeadline starts every run it missed, the earliest
# first, not the latest only.
bug catchUpEvery FuzzCron Runs $cron 's/for hi := now; due\.Before\(hi\); \{/for hi := now; false; {/'
# A missed run starts after its StartingDeadline.
bug pastDeadline FuzzCron Runs $cron 's/minute\.Add\(-j\.StartingDeadline\)/minute.Add(-2 * j.StartingDeadline)/'
# A StartingDeadline lets a run start a minute later than it says.
bug minuteLate FuzzCron Runs $cron 's/minute\.Add\(-j\.StartingDeadline\)/minute.Add(-time.Minute).Add(-j.StartingDeadline)/'
# A StartingDeadline near the longest Duration overflows, and its job
# never runs.
bug deadlineOverflows - - $cron 's/minute\.Add\(-j\.StartingDeadline\)\.Add\(-time\.Nanosecond\)/minute.Add(-j.StartingDeadline - 2*time.Nanosecond)/'
# The minute a job is late by is counted on UTC's clock, not its zone's.
bug utcMinute FuzzCron Runs $cron 's/later\(later\(j\.last, j\.since\), minute\.Add\((.*?)\n/later(later(j.last, j.since), now.Add($1\n\t_ = minute\n/'
# A resumed job runs again the minute its State names.
bug resumeAgain FuzzCron Runs $cron 's/f\.last, f\.since = t\.AsTime\(\)\.In\(j\.Location\), time\.Time\{\}/f.last, f.since = t.AsTime().In(j.Location).Add(-time.Nanosecond), time.Time{}/'
# A job added or enabled on a clock stepped back catches up on checked minutes.
bug reopenMinute FuzzCron Runs $cron 's/since := later\(c\.checked, now\)/since := now/'
# Activation rounded down to a UTC minute can predate a local minute.
bug utcActivation FuzzCron Runs $cron 's/j\.fresh\((now|since)\)/j.fresh($1.Truncate(time.Minute))/g'
# A clock stepped back runs again what it checked before: a job added
# meanwhile runs minutes already checked.
bug stepBack FuzzCron Runs $cron 's/return !now\.Before\(c\.checked\.Add\(time\.Minute\)\)/return now.Truncate(time.Minute) != c.checked/'
# A clock stepped back and put right is read again only when the minute
# checked comes round on it.
bug uncappedWait FuzzCron Runs $cron 's/d := min\(c\.checked\.Add\(time\.Minute\)\.Sub\(now\), time\.Minute\)/d := c.checked.Add(time.Minute).Sub(now)/'
# A minute that clocks repeat runs twice.
bug repeatTwice FuzzNext Next $spec 's/, repeated\(m\)//'
# An hour skipped across a clock change misses the first matching minute.
bug skipChange FuzzNext Next $spec 's/return change/return next/'
# A day must match both day fields when both are restricted.
bug bothDays FuzzNext Next $spec 's/\tif s\.domStar \|\| s\.dowStar \{/\tif true {/'
# 5#2 names the month's third Friday.
bug nthWeek FuzzNext Next $spec 's/\(d-1\)\/7\+1/(d-1)\/7/'
# Next looks ten years ahead, and misses February 29 on a weekday.
bug shortSearch - - $spec 's/const maxYears = 41/const maxYears = 10/'
# Forbid starts a run beside the previous one.
bug forbidAllows FuzzCron 'Runs|State|Ends|OnFailure' $cron 's/\t\t\treturn ErrRunning\n/\t\t\tbreak\n/'
# Replace leaves the previous run going.
bug replaceKeeps FuzzCron 'Ends|OnFailure' $cron 's/_ = c\.p\.Exit\(old\.pid, ReasonReplaced\)/_ = old/'
# A run past its Timeout is not told to exit.
bug noTimeout FuzzCron 'Ends|OnFailure' $cron 's/\t\t\t_ = c\.p\.Exit\(r\.pid, ReasonTimeout\)\n//'
# A Timeout is compared with the wall clock, which may have stepped.
bug wallTimeout FuzzCron 'Ends|OnFailure' $cron 's/time\.Until\(r\.deadline\)/r.deadline.Sub(c.now())/g'
# A removed job's runs go on past their Timeout.
bug lostTimeout FuzzCron 'Ends|OnFailure' $cron 's/(\tfor _, r := range c\.runs \{\n)(\t\tif !r\.deadline\.IsZero\(\) && time\.Until\(r\.deadline\) <= 0 \{)/$1\t\tif c.find(r.r.Job) == nil {\n\t\t\tr.deadline = time.Time{}\n\t\t}\n$2/'
# Forbid's skipped run does not count as come due: the State leaves it
# out, and the run starts late once the previous one ends.
bug forbidForgets FuzzCron 'State|Runs' $cron 's/(c\.p\.Log\(\)\.Info\("cron: skipped a run[^\n]*\n)\t\tj\.last = due\n/$1/'
# A run that ends normally is reported a failure.
bug failsNormal FuzzCron OnFailure $cron 's/\tcase d\.Reason == proc\.ReasonNormal:\n\t\tj\.failure = ""\n//'
# A run is not linked to the cron process, and outlives it.
bug unlinked FuzzCron 'Ends|OnFailure' $cron 's/\}, proc\.LinkParent\(\), proc\.WithLabel\(/}, proc.WithLabel(/'
# EnableJob starts a run missed while the job was disabled.
bug enableCatchesUp FuzzCron Runs $cron 's/j\.Disabled, j\.since = false, since/j.Disabled = false/'
# AddJob of a name taken adds a second job of that name.
bug addReplaces - - $cron 's/\t\tif c\.find\(j\.Name\) != nil \{\n\t\t\treturn ErrJobExists\n\t\t\}\n//'
# AddJob is taken from another node, whose id names another job, or none.
bug addAnywhere - - $cron 's/\t\tif !c\.local\(m\.From\) \{/\t\tif false {/'
# Disabling a job there is not succeeds.
bug disableNothing FuzzCron Control $cron 's/(\t\tj := c\.find\(op\.Disable\)\n\t\tif j == nil \{\n\t\t\treturn )ErrNoJob/${1}nil/'
# A run that cannot start counts as come due, and no successor starts it.
bug spawnFailCounts - - $cron 's/(\t\tc\.failed\(j, r, err\.Error\(\)\)\n)\t\treturn false\n/$1\t\tj.last = due\n/'
# RunJob's run is not its job's last.
bug runForgotten FuzzCron 'State|Runs' $cron 's/(\t\tif err := c\.start\(j, j\.at\(later\()/\t\tlast := j.last\n$1/; s/(\t\tif err := c\.start\(j, j\.at\(later\([^\n]*\n\t\t\treturn err\n\t\t\}\n)/$1\t\tj.last = last\n/'
# The State does not tell of RunJob's run until another comes due.
bug runUnreported FuzzCron State $cron 's/(\t\tif err := c\.start\(j, j\.at\(later\([^\n]*\n\t\t\treturn err\n\t\t\}\n)\t\tc\.report\(c\.state\(\)\)\n/$1/'
# RunJob runs a job in a minute before its last run's, and the State goes
# back.
bug runGoesBack FuzzCron 'Runs|State' $cron 's/later\(minute, later\(j\.last, (j\.minute\(j\.since\))\)\)/later(minute, $1)/'
# RunJob's run is of UTC's minute, not the job's, and the schedule's of the
# same minute starts as well.
bug runInUTCMinute FuzzCron Runs $cron 's/minute := j\.minute\(now\)\n\t\t\/\//minute := now.Truncate(time.Minute)\n\t\t\/\//'
# RunJob's run is of the last minute checked, one yet to come once a clock
# that jumped ahead is put right.
bug runInCheckedMinute FuzzCron 'Runs|State' $cron 's/minute := j\.minute\(now\)\n\t\t\/\//minute := j.minute(since)\n\t\t\/\//'
# RunJob runs a job in a minute before it was activated, and a successor
# owes what came between.
bug runBeforeActivation FuzzCron 'Runs|State' $cron 's/later\(minute, later\(j\.last, j\.minute\(j\.since\)\)\)/later(minute, j.last)/'
# RunJob's run takes the place of one missed that the job still owes.
bug runTakesPlace FuzzCron 'Runs|State|Control' $cron 's/if c\.overdue\(now\) && !j\.Disabled \{/if false {/'
# RunJob starts the schedule's run of the minute as well as its own.
bug runBesideDue FuzzCron 'Runs|State|Control|OnFailure' $cron 's/ && due\.Before\(minute\)//'
# RunJob starts a run that a disabled job missed.
bug disabledOwes FuzzCron 'Runs|State' $cron 's/if c\.overdue\(now\) && !j\.Disabled \{/if c.overdue(now) {/'
# RunJob starts a run missed in a minute checked before the clock stepped
# back.
bug runReopens FuzzCron 'Runs|State' $cron 's/if c\.overdue\(now\) && !j\.Disabled \{/if !j.Disabled {/'
# RunJob does not run a disabled job.
bug runNotDisabled FuzzCron Control $cron 's/(\t\tj := c\.find\(op\.Run\)\n\t\tif j == nil) \{/$1 || j.Disabled {/'
# A run that Forbid refuses RunJob counts as come due.
bug refusedCounts FuzzCron State $cron 's/\t\t\treturn ErrRunning\n/\t\t\tj.last = r.Time\n\t\t\treturn ErrRunning\n/'
# RunJob says that a run which could not start did.
bug runNotStarted - - $cron 's/(\t\tif err := c\.start\(j, j\.at\(later\([^\n]*; )err != nil \{/$1errors.Is(err, ErrRunning) {/'
# The cron process replies to a caller of another node on its own
# goroutine, which waits for a dial.
bug replyInline - - $cron 's/\t\t\tif c\.local\(m\.From\) \{/\t\t\tif true {/'

[ "$mode" != list ] || exit 0
bugs=${BUGS:-}
for name in ${bugs//,/ }; do
  [[ $ran == *,$name,* ]] || fail "$name: no such bug"
done
[ "$failures" -eq 0 ] && echo "ok: every bug caught" || echo "$failures failed"
[ "$failures" -eq 0 ]
