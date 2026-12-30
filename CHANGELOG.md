# Changelog

All notable changes to this project are documented here.
Format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

### Added
- Cancellation. Ctrl-C, SIGTERM or closing the terminal stops every
  running command, marks unfinished puffs `cancelled`, and saves and
  prints the result (exit code 1). It used to kill mushmellow on the
  spot, leaving `state.json` at `running` forever. Nothing new starts
  after a cancel, cleanup puffs and handlers included; `halt` still
  lets those run. `Dispatcher.RunContext` is the same thing in Go.
- `--json` on `run` and `validate`: stdout carries exactly one JSON
  object and nothing else — the full Runtime State for `run`, the
  expanded node set for `validate`. Exit codes are the same in either
  mode. With `--branch`, the variant that ran is in `invoked_puff`.
- `mushmellow version` and `--version`. The version is injected at
  build time via `-ldflags`; a plain `go build` reports `dev`.
- `Dispatcher.Output`: step output (messages, shell stdout/stderr,
  and member calls) streams live in human mode instead of only
  reaching the log files. Unset, the scheduler writes to no stream.
- `mushmellow run <puff> --branch KEY=VALUE` (repeatable): on-demand
  branching, wired to `Graph.ExpandOnDemand`. Reuses the exact same
  `ExpandPuff` mechanism static (`branch: matrix:`) branching already
  uses — the two never diverge into separate code paths. Ephemeral:
  the variant exists only for this one invocation, never written back
  into the workspace file. Branch name is a deterministic,
  order-independent join of the override keys/values, so the same
  override set given in any flag order produces the same name.
  Verified end to end: the override reaches the actual running
  process's environment, not just the recorded state.
  Scope note, stated in code and here: on-demand branching branches
  the invoked puff itself; it does not cascade to whatever might
  depend on it (unlike static branching, which does cascade downstream
  — see `Graph.ExpandOnDemand`'s doc comment for why that asymmetry is
  the right default for the CLI use case, and where to extend it if a
  real workflow needs the cascade too).
- `Skipped` — a genuine sixth status, distinct from `Blocked`.
  `Blocked` now means an actual failure occurred somewhere in the
  chain; `Skipped` means nothing failed, the puff just never ran (an
  `on:"failure"` edge whose watched puff succeeded, a `when:`
  precondition that wasn't met, or a cascade from an upstream puff
  that was itself `Skipped`). Closes the conflation flagged in the
  previous entry.
- `state.CascadeStatus(upstream)` decides what an `on:"success"`
  dependent inherits when upstream didn't satisfy success:
  `Failed`/`Blocked` upstream → `Blocked` (a real failure happened);
  `Cancelled` upstream → `Cancelled`; anything else → `Skipped`.
- `on:"failure"` edges now also fire on a `Recovered` upstream, not
  only `Failed` — a puff that failed and was then explicitly
  recovered by its own self-handler still failed first, and an
  external `on:"failure"` watcher exists to react to failures even
  ones handled internally too.
- `PuffState.BlockedBy` renamed to `Reason` (JSON: `blocked_by` →
  `reason`) — it now explains `Blocked`, `Skipped`, and `Cancelled`
  alike, not just `Blocked`.
- `when:` external preconditions: `file_contains`, `env_set`,
  `env_equals`, `command_ok`, `port_open`. Evaluated exactly once, at
  the moment a puff's dependency edges are already satisfied and it
  would otherwise dispatch — not polled repeatedly, not pre-checked at
  parse time, since the world (a file's contents, an env var, a port)
  can change between parse and dispatch. A puff whose criteria aren't
  met ends `blocked`, with a human-readable reason
  (`when: env "X" is set`), not a silent no-op. `Criterion.Validate()`
  catches missing required fields per kind (e.g. `port_open` without a
  `port`) at parse time, not dispatch time.
- `internal/state`: Runtime State types (`Run`, `PuffState`, `Attempt`)
  and persistence to `.mushmellow/runs/<run_id>/state.json`. Five
  terminal statuses (`success`/`failed`/`recovered`/`blocked`/`cancelled`)
  plus full attempt history per puff, not just the last attempt.
- `internal/scheduler`: the Dispatcher. Executes a puff's dependency
  closure — never "the whole workflow", since that object doesn't
  exist at runtime — with per-edge readiness evaluation
  (`on:"success"`/`"failure"`/`"always"`), per-profile worker pools,
  puff-level retries with backoff, self-handlers (never swallow a
  failure unless `recover: true` is explicit), external `on:"failure"`
  dependents, and blocking member-call delegation with its own nested
  Runtime State file (referenced, never inlined).
- `on_failure: halt` implemented: on an unrecovered failure, stops
  dispatching new non-exempt puffs and sends SIGTERM (then SIGKILL
  after a grace period) to in-flight non-exempt processes. Puffs whose
  readiness depends on `on:"failure"`/`on:"always"` are exempt and
  allowed to finish.
- `mushmellow run <puff>` CLI command.
- `examples/portable`: a workspace using only shell builtins
  (`true`/`false`/`echo`), so `run` behavior can be exercised without
  cargo/go being installed — `examples/basic` stays illustrative-only,
  it's never actually executed.

### Changed
- Commands run in their own session, without a terminal. That is what
  lets everything they start be stopped together, but it means they
  can no longer prompt on the terminal (`sudo`, an SSH passphrase).
- Errors are one line on stderr (`mushmellow: ...`), without cobra's
  usage block or a second copy of the message.
- Runtime State is now persisted after every scheduling step, not
  once at the end of a run, and written atomically (temp file in the
  same directory, fsync, rename). Previously a reader mid-run saw no
  `state.json` at all and a crash mid-run left no record. Foundation
  for the control-plane work: a daemon's clients need live state, and
  supervision will need persisted state to reconcile against after a
  restart. `state.Run.Marshal` and `state.WriteState` are the new
  building blocks; `Save` is now a thin wrapper over them.
  Known limit: a retry in progress inside a single puff is only
  persisted when that puff's goroutine finishes, not between its
  attempts.

### Removed
- `--verbose`/`-v`: it was declared but nothing read it.

### Fixed
- `go install github.com/dominionthedev/mushmellow@latest` works. Go
  refuses to install a module whose `go.mod` has `replace` directives,
  so both are gone.
- Some malformed workspace files crashed mushmellow instead of
  reporting a parse error. One of those directives pinned `yaml.v3` to
  a commit just before v3.0.1, which has the fix.
- `on_failure: halt` signalled only the shell, so the commands it had
  started kept running and held the run open. It now stops the whole
  process group, and reaches into member calls and retry backoff.
- A puff now stays `running` until its self-handler and artifact check
  finish. It used to turn `failed` first, so if another puff finished
  meanwhile, dependents were blocked despite `recover: true` and the
  run could end with the handler still going.
- `member: path::puff` ran the *parent's* puff of that name: the lookup
  walked upward from the member's folder and found the parent's
  `mushmellow.yaml` first. It now searches only the member's own
  folder, and fails the step if there is no member file there.
- `evaluateReadiness` used to short-circuit to `ready=true` for any
  puff with zero `depends_on` edges, which meant a dependency-free
  puff with a `when:` block would skip the check entirely and always
  run. Caught while wiring `when:` in; regression test
  (`TestRun_When_NoDependencies_StillChecked`) added.
- `state.NewRunID` collided on runs invoked in quick succession — it
  took the *leading* hex digits of a nanosecond timestamp, which are
  the digits least likely to differ between nearby calls. Replaced
  with `crypto/rand`. Regression test added
  (`TestNewRunID_NoCollisions`).
- README's `go install ...@latest` instruction was unusable — the
  module has no tags or public releases yet. `Makefile`'s `.PHONY`
  was also missing the `install` target.

### Known limitations
- `when:` criteria evaluation happens on the main dispatch loop's scan
  (not inside a per-node goroutine), so a slow criterion (e.g.
  `port_open` against an unreachable host, up to its 2s timeout) delays
  the scan reaching other nodes later in that same pass. It does not
  hold the dispatcher's mutex while doing so, so it doesn't stall other
  puffs' status updates — just adds latency to when they're noticed as
  ready.
- On Windows, halt and cancel stop only the shell, not what it
  started.
- A process that moves itself into a new session (`setsid`, a daemon)
  is not stopped by halt or cancel. It no longer holds the run open.
- Two independent branch sources converging on the same downstream
  puff (true diamond convergence across two branch sources) is
  undefined behavior. Mixed branched + unbranched dependencies on one
  node are handled correctly.
