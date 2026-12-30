# 🍡 mushmellow

**Soft workflows. Hard execution.**

A deterministic, local-first orchestration runtime for development
workflows. You declare puffs (units of work) and their dependencies in
YAML; mushmellow resolves them into a DAG, runs what's runnable
concurrently within resource budgets you define, and gives you an honest
account of what happened and why.

> **Status: pre-1.0.** It runs real workflows today, but there is no
> tagged release yet and the file format and JSON output may still
> change. See the [roadmap](#roadmap) for what isn't built.

## Why

Most task runners (Make, Taskfile) give you dependency ordering and
nothing else. Most workflow engines (GitHub Actions, Dagger) assume
disposable cloud runners and bake in their own isolation model.
Mushmellow is neither: it's built for a local machine you actually care
about the resource usage of, with a failure model precise enough to
tell you not just "it failed" but _what_ failed, _what got blocked
because of it_, and _whether a handler already dealt with it_.

Mushmellow does not attempt to provide isolation itself. If you want a
puff sandboxed, run mushmellow inside something that provides that
(a container, [Runbox](https://github.com/dominionthedev/runbox), etc).

## Concepts

- **Workspace** — the root `mushmellow.yaml`. Where execution is valid.
- **Puff** — the smallest unit of orchestration. A named sequence of
  steps (`run` a command, `echo` a message, or call into a `member`),
  with optional dependencies, a profile, retry/pool overrides, declared
  artifacts, a failure self-handler, and branch variance.
- **Profile** — a puff's execution environment: env vars, shell,
  working directory, and a worker-pool concurrency budget. No
  "isolation type" — see [Why](#why).
- **Branching** — declare a puff as a matrix (e.g. vary an env var
  across values) and mushmellow expands it into sibling puffs named
  `puff@value` at graph-build time, cascading the expansion to every
  puff downstream of it. Fully static and deterministic — no runtime
  graph mutation. For a one-off variant, use `run --branch KEY=VALUE`.
- **Preconditions** — `when:` runs a puff only if the world is ready:
  a file contains some text, an env var is set or has a value, a
  command exits 0, or a port is open. Checked once, right before the
  puff would start.
- **Members** — a subfolder with its own `*.mushmellow.yaml` is a
  self-contained workspace a parent puff can call into (blocking,
  synchronous), without merging into one cross-folder graph.
- **Failure model** — a failed puff blocks everything downstream of it
  (reachability from the failure point), nothing else. Puffs can
  declare a self-handler (cleanup/notify, doesn't swallow the failure
  unless it sets `recover: true`), or another puff can watch for a
  failure from outside by depending on it with `on: failure`. Set
  `on_failure: halt` on the workspace to stop everything else on the
  first failure instead.

## Install

Needs Go 1.22 or newer.

```bash
git clone https://github.com/dominionthedev/mushmellow
cd mushmellow
make build
```

That gives you `bin/mushmellow`. `make install` also copies it to
`/usr/local/bin`, which may need `sudo`.

`go install ...@latest` doesn't work yet: Go refuses it for modules
with `replace` directives, which `go.mod` currently has.

Tested on Linux. It also builds for macOS and Windows, but isn't tested
there. On Windows, stopping a run only stops the shell, not the commands
it started.

## Example

Save this as `mushmellow.yaml`:

```yaml
profiles:
  checks:
    pool: 2 # up to two of these at once

puffs:
  lint:
    profile: checks
    steps:
      - run: echo "lint ok"

  test:
    profile: checks
    retries: 1
    steps:
      - run: echo "2 tests failed"; exit 1
    on_failure:
      steps:
        - echo: "cleaning up test data"

  package:
    depends_on:
      - puff: lint
      - puff: test
    steps:
      - echo: "packaging"

  notify:
    depends_on:
      - puff: package
        on: always
      - puff: test
        on: failure
    steps:
      - echo: "tests failed, nothing was packaged"
```

Then run a puff. Mushmellow runs it and everything it depends on, never
the whole file:

```console
$ mushmellow run notify
lint ok
2 tests failed
2 tests failed
cleaning up test data
tests failed, nothing was packaged

run 69a5467722 (invoked: notify)
PUFF                         STATUS     NOTES
test                         failed      self_handler(recovered=false) attempts=2
notify                       success
package                      blocked    blocked by test
lint                         success

state: .mushmellow/runs/69a5467722/state.json
```

[`examples/portable`](./examples/portable/mushmellow.yaml) shows more
and needs nothing but a shell.

## Usage

| Command | What it does |
| --- | --- |
| `mushmellow validate` | Checks the workspace and lists every puff after branch expansion. Runs nothing. |
| `mushmellow run <puff>` | Runs a puff and its dependencies. |
| `mushmellow run <puff> --branch KEY=VALUE` | Runs a one-off variant with that env var set. Repeatable. |
| `mushmellow version` | Prints the version (`dev` for a local build). |

`run` exits 0 if the puff you asked for ends as `success` or
`recovered`, and 1 otherwise.

Every puff ends in one of six statuses:

| Status | Meaning |
| --- | --- |
| `success` | All steps passed. |
| `failed` | Failed, retries included, and nothing recovered it. |
| `recovered` | Failed, but its handler declared `recover: true`. |
| `blocked` | Never ran, because something upstream failed. |
| `skipped` | Never ran, but nothing broke, e.g. an unmet `when:`. |
| `cancelled` | Stopped or never started, because of a halt or a cancelled run. |

**Stopping a run.** Ctrl-C stops every running command and what it
started, then still saves and prints the result. Nothing new starts
after that, cleanup puffs and handlers included.

**No terminal prompts.** Commands run without a terminal, so anything
that asks for a password (`sudo`, an SSH passphrase) fails instead of
waiting.

**From other tools.** `run --json` and `validate --json` print one JSON
object on stdout and nothing else. While a run is in progress, its
current state is in `.mushmellow/runs/<run_id>/state.json`, with each
puff's output under `logs/` next to it.

## Roadmap

Next:

- [ ] A local daemon, so editors and other tools can start, watch, and
      cancel runs
- [ ] Service puffs: long-running processes that are kept alive

Later:

- [ ] `{{...}}` interpolation and a global context file
- [ ] Artifact drift detection and snapshots (today mushmellow only
      records whether each declared path exists)
- [ ] Styled terminal output
- [ ] Lua DSL, once YAML stops being enough

See the [changelog](./CHANGELOG.md) for what's already in.

## License

[MIT](./LICENSE)
