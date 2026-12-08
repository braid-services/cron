# CLAUDE.md

Guidance for Claude Code (claude.ai/code) working in this repository.

`braid.services/cron`, package `cron`, runs jobs on crontab schedules
from a braid.services/proc process the application starts. Every run is a
process of its own, whose exit reason is its result. A job runs once in a
cluster when its cron process is a braid.services/leader singleton.

It is ported from floatdrop/grpcproc v0.17.0's cron package; grpcproc is
frozen: nothing is fixed there. [PLAN.md](PLAN.md) says what comes and in
what order, until v0.1.0.

## Working rules

- **The cron process waits on nothing but its mailbox and the clock.** It
  wakes at the start of each minute by the wall clock and starts what is
  due. Nothing that waits on a peer runs on its goroutine: a run calls or
  sends from its own process, and a reply to a caller on another node goes
  from a goroutine of its own, as `Msg.Reply` waits for a dial.
- **A run is a process.** It is spawned with `SpawnMonitor` and
  `LinkParent`, labelled `cron:<job>`; its exit reason is its result, a
  `Timeout` or a `Replace` is an `Exit`, and it ends with the cron process.
- **Time is the wall clock's, in each job's zone.** The process reads it
  through `now`, which the tests offset to step the clock; nothing else
  reads `time.Now` for a schedule. A minute clocks skip does not exist; one
  they repeat runs the first time only.
- **Every promise is checked from outside.** What the package promises
  shows in which runs start, how each ends, what `OnFailure` hears and what
  `State` says, so each promise has a test, and the fuzzers' checkers check
  it on every run: `FuzzNext` against a walk minute by minute, `FuzzCron`
  against what the `Schedule` alone owes. One that rests on proc names the
  proc invariant it builds on. There is no model: a model comes if a bug
  put back escapes both.
- **Target modern Go.** Invoke the `modern-go-guidelines:use-modern-go` skill
  before writing Go here, and follow it: prefer `slices`, `maps`, `cmp`,
  range-over-func, and the rest of what Go 1.27 offers over legacy patterns.
  (If the skill is not listed, install it:
  `/plugin install modern-go-guidelines@goland-claude-marketplace`.)
- **Never reimplement the standard library.** No hand-rolled `max`/`min`,
  `slices.Contains`, `slices.SortFunc`, `maps.Keys`, `cmp.Or`, `errors.Join`,
  `sync.OnceValue`. If a builtin or stdlib function does it, call it.
- **Dependencies are the standard library, braid.services/proc,
  braid.services/actor and protobuf**; for the tests, proc's `proctest`,
  `time/tzdata`, and braid.services/leader for the singleton's test. What
  cron needs of proc or actor is changed there, not worked around here.
- **Names on the wire say `braid`, names seen from Go say `cron`:** the
  proto package `braid.cron.v1`; error prefixes `cron: `.
- **Comments are short.** State what the code does or which invariant it
  carries, in one line where possible. Do not narrate the change, justify the
  edit, compare with the previous version, or record history: the deep
  rationale belongs in `docs/DESIGN.md` and in commit messages.
- **Review every change before committing it.** Run the gate below, then run
  the `code-review` skill over the diff, uncommitted changes included, and act
  on its findings; re-run it after a large follow-up change. A change is not
  finished, and not committed, until both pass. Only a trivial edit to prose
  or a test may skip the review.
- **Check behaviour claims against the code.** A README, godoc or DESIGN
  sentence about what the package does is a claim a reviewer verifies line by
  line; write it as one.
- **Before 1.0, prefer the cleaner API and the cleaner wire.** A minor
  release may break either; the release notes say how to move.
- **Before pushing:** fetch `origin/main` and rebase on it, then run the
  gate.

## Commands

```sh
go test -race -count=1 ./...                         # the suite; always with -race
go vet ./... && golangci-lint run ./...              # lint (config in .golangci.yml)
test -z "$(gofmt -l .)"                              # formatting gate
buf lint && buf generate                             # after editing a .proto
go test -run '^$' -fuzz '^FuzzCron$' -fuzztime 5m .  # FuzzNext, FuzzParse too
scripts/bugs.sh                                      # each bug put back fails a test
scripts/bugs.sh fuzz 10m                             # and a fuzzer, the promise it breaks named
scripts/invariants.sh                                # every invariant of docs/INVARIANTS.md has a guard
(c=$(mktemp -d) && trap 'rm -rf "$c"' EXIT && GOCACHE=$c go run github.com/go-gremlins/gremlins/cmd/gremlins@v0.7.0 unleash --exclude-files '/' --timeout-min 60s --threshold-efficacy 100 .)  # mutation: operators flipped
ALLOW=testdata/mutation/equivalent.txt scripts/mutate.sh . /tmp/mutation  # mutation: statements and branches removed
```

`buf generate` needs `protoc-gen-go` v1.36.12, the version CI regenerates
with.

The gate, as CI runs it. Run it before committing:

```sh
test -z "$(gofmt -l .)" && go vet ./... && golangci-lint run ./... \
  && scripts/invariants.sh && go test -race -count=1 ./...
```

CI also checks, and so does a change that touches them before it is
committed: that `buf lint` passes and `buf generate` changes no `.pb.go`;
coverage at 100%, which prints nothing when no statement is left unrun;
and that each bug of `scripts/bugs.sh`, put back, fails a test:

```sh
go test -count=1 -coverprofile=coverage.out . >/dev/null \
  && awk 'NR > 1 && $2 > 0 { runs[$1] += $NF } END { for (b in runs) if (runs[b] == 0) print b }' coverage.out
scripts/bugs.sh
```

To work on cron with proc, a `go.work` (ignored by git) in this directory
with `use . ../proc` builds against the checkout beside it.

## Tooling caveats

- **golangci-lint v2** (CI pins v2.15.0) with `revive`'s `unused-receiver`
  and `unused-parameter` only, and `revive` excluded for `_test.go`.
