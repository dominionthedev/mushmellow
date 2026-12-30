// Package scheduler executes a graph.Graph: readiness evaluation per
// edge condition, per-profile worker pools, retries, self-handlers,
// member-call delegation, and isolate/halt failure propagation. This
// is where Runtime State (internal/state) gets written.
package scheduler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/dominionthedev/mushmellow/internal/graph"
	"github.com/dominionthedev/mushmellow/internal/puff"
	"github.com/dominionthedev/mushmellow/internal/state"
	"github.com/dominionthedev/mushmellow/internal/workspace"
)

// errHalt is the cancellation cause when a failure in halt mode, not
// the caller, stopped a puff.
var errHalt = errors.New("halt")

// Dispatcher executes one invocation's dependency closure.
type Dispatcher struct {
	Root  *workspace.Root
	Graph *graph.Graph

	// Output, if non-nil, receives a live copy of every step's
	// output (message text, and shell stdout/stderr) as it runs, in
	// addition to the normal per-attempt log file. Left nil, the
	// Dispatcher never writes anything to any stream on its own -
	// execution and presentation stay separate, so a caller wanting
	// structured output only (JSON, piped into another tool) gets
	// exactly that and nothing else mixed into the stream. The CLI
	// wires this to os.Stdout for its human-readable report and
	// leaves it nil for --json. It need not be safe for concurrent
	// use: writes from parallel puffs are serialized.
	Output   io.Writer
	outputMu sync.Mutex // guards writes to Output

	mu      sync.Mutex // guards State and pools bookkeeping below
	writeMu sync.Mutex // serializes persist() so snapshots hit disk in order
	State   *state.Run
	pools   map[string]chan struct{}

	// runCtx ends when the caller cancels the run and stops
	// everything. haltCtx is derived from it, and ends as well when a
	// failure triggers halt mode; exempt puffs run under runCtx, all
	// others under haltCtx. See contextFor.
	runCtx  context.Context
	haltCtx context.Context
	halt    context.CancelCauseFunc
}

// New builds a Dispatcher over an already-built graph.
func New(root *workspace.Root, g *graph.Graph) *Dispatcher {
	return &Dispatcher{Root: root, Graph: g}
}

// Run is RunContext without a way to cancel.
func (d *Dispatcher) Run(invokedPuff string) (*state.Run, error) {
	return d.RunContext(context.Background(), invokedPuff)
}

// RunContext executes invokedPuff's full dependency closure to
// completion, persisting Runtime State as it goes. Returns the final
// state even on failure — a failed run is not a Go error, it's a
// status.
//
// Cancelling ctx is the same kind of outcome: running commands are
// stopped, puffs that didn't finish end Cancelled, and the complete
// state is saved and returned. Nothing new starts after that, cleanup
// puffs (on: failure/always) and self-handlers included - unlike halt,
// which lets those run.
func (d *Dispatcher) RunContext(ctx context.Context, invokedPuff string) (*state.Run, error) {
	d.setContext(ctx)
	defer d.halt(nil)

	closure, err := d.Graph.Closure(invokedPuff)
	if err != nil {
		return nil, err
	}

	d.State = &state.Run{
		RunID:         state.NewRunID(),
		InvokedPuff:   invokedPuff,
		Workspace:     d.Root.Dir,
		OnFailureMode: string(d.Root.EffectiveOnFailure()),
		StartedAt:     time.Now(),
		Puffs:         map[string]*state.PuffState{},
	}

	base := d.Root.BaseProfile()
	d.pools = map[string]chan struct{}{}
	for name, node := range closure {
		prof := d.resolveProfile(node.Puff.Profile)
		pool := puff.ResolvePool(&node.Puff, prof, &base)
		if _, ok := d.pools[prof.Name]; !ok {
			d.pools[prof.Name] = make(chan struct{}, pool)
		}
		d.State.Puffs[name] = &state.PuffState{
			Status:       state.Pending,
			Profile:      prof.Name,
			ResolvedPool: pool,
			Branch:       node.Puff.BranchName,
			MaxRetries:   d.resolveRetries(&node.Puff),
		}
	}

	doneCh := make(chan string, len(closure))
	dispatched := map[string]bool{}

	var dispatchReady func()
	dispatchReady = func() {
		for name, node := range closure {
			ps := d.State.Puffs[name]
			d.mu.Lock()
			terminal := ps.Status.IsTerminal()
			d.mu.Unlock()
			if dispatched[name] || terminal {
				continue
			}
			ready, reason, doomedStatus := d.evaluateReadiness(node)
			if d.runCtx.Err() != nil {
				// Checked after evaluating, since a when: command
				// may have been what the cancellation interrupted.
				ready, reason, doomedStatus = false, cancelReason(d.runCtx, "never dispatched"), state.Cancelled
			}
			if doomedStatus != "" {
				d.mu.Lock()
				ps.Status = doomedStatus
				ps.Reason = reason
				d.mu.Unlock()
				doneCh <- name // trigger a rescan of its own consumers
				continue
			}
			if !ready {
				continue
			}
			dispatched[name] = true
			d.mu.Lock()
			ps.Status = state.Running
			ps.StartedAt = time.Now()
			d.mu.Unlock()
			go func(n string, nd *graph.Node) {
				d.execute(n, nd)
				doneCh <- n
			}(name, node)
		}
	}

	dispatchReady()
	_ = d.persist()
	completed := 0
	for completed < len(closure) {
		<-doneCh
		completed = d.countTerminal(closure)
		dispatchReady()
		_ = d.persist()
	}

	d.mu.Lock()
	d.State.EndedAt = time.Now()
	d.mu.Unlock()
	if err := d.persist(); err != nil {
		return d.State, fmt.Errorf("saving run state: %w", err)
	}
	return d.State, nil
}

// persist writes the current Runtime State to disk. Called after every
// scheduling step, so every status transition becomes visible to
// readers (a daemon's clients, another process) while the run is still
// in flight, and a crash mid-run leaves the last known state behind
// instead of nothing. The snapshot is marshaled under d.mu, but the
// file write happens outside it - disk I/O must not stall goroutines
// updating their own puffs. writeMu keeps concurrent calls ordered, so
// an older snapshot can never land after a newer one.
//
// Run drops the error from intermediate calls on purpose: a failed
// one is not worth aborting the run over, and a persistent problem
// (read-only disk, no space) will surface from its final call.
func (d *Dispatcher) persist() error {
	d.writeMu.Lock()
	defer d.writeMu.Unlock()

	d.mu.Lock()
	data, err := d.State.Marshal()
	runID := d.State.RunID
	d.mu.Unlock()
	if err != nil {
		return err
	}
	return state.WriteState(d.Root.Dir, runID, data)
}

func (d *Dispatcher) countTerminal(closure map[string]*graph.Node) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for name := range closure {
		if d.State.Puffs[name].Status.IsTerminal() {
			n++
		}
	}
	return n
}

// evaluateReadiness checks every edge of node against current
// (possibly still-pending) upstream status. Returns ready=true only
// once every edge is both terminal and satisfied, AND every When
// precondition (if any) is met at that moment.
//
// When ready is false and doomedStatus is non-empty, this node will
// never run - dispatch should record doomedStatus (Blocked, Skipped,
// or Cancelled) rather than leaving it Pending forever:
//   - Blocked: a real failure happened - either the direct upstream
//     Failed, or it was itself Blocked (cascading a failure further
//     up the chain).
//   - Skipped: nothing failed. An on:"failure" edge whose upstream
//     never actually failed (it succeeded, or was itself
//     Skipped/Cancelled), or a when: precondition that wasn't met.
//   - Cancelled: the upstream was Cancelled by a halt, and this node
//     inherits that rather than being mislabeled as a failure.
//
// When both ready and doomedStatus are empty/false, at least one edge
// is still pending - try again once more nodes complete.
func (d *Dispatcher) evaluateReadiness(node *graph.Node) (ready bool, reason string, doomedStatus state.Status) {
	d.mu.Lock()
	allTerminal := true
	for _, e := range node.Edges {
		up := d.State.Puffs[e.Puff]
		if !up.Status.IsTerminal() {
			allTerminal = false
			continue
		}
		cond := e.EffectiveCondition()
		if !edgeSatisfied(cond, up.Status) {
			d.mu.Unlock()
			if cond == puff.OnFailureCond {
				// the failure this puff was watching for never
				// happened at that exact upstream node - nothing
				// broke, so this is a skip, not a block.
				return false, fmt.Sprintf("on:\"failure\" never met - %s ended %s", e.Puff, up.Status), state.Skipped
			}
			return false, e.Puff, state.CascadeStatus(up.Status)
		}
	}
	d.mu.Unlock()
	if !allTerminal {
		return false, "", ""
	}

	// Criteria evaluation can block on I/O (file reads, exec,
	// network dials up to a few seconds for port_open) - it must not
	// run while holding d.mu, or every other goroutine trying to
	// update its own PuffState stalls behind it.
	if len(node.Puff.When) > 0 {
		met, unmetReason := evaluateCriteria(d.runCtx, d.Root.Dir, node.Puff.When)
		if !met {
			return false, unmetReason, state.Skipped
		}
	}
	return true, "", ""
}

// evaluateCriteria checks every When precondition on node, in order,
// stopping at the first unmet one. Evaluated exactly once, at the
// moment the node would otherwise dispatch (all edges already
// satisfied) - not polled repeatedly and not pre-checked at parse
// time, since the world (a file's contents, an env var, a port) can
// change between parse and dispatch. A snapshot taken once here is
// the answer committed to; this node will not be re-checked later if
// the world changes after this call.
func evaluateCriteria(ctx context.Context, workspaceDir string, criteria []puff.Criterion) (met bool, unmetReason string) {
	for _, c := range criteria {
		ok, err := evaluateCriterion(ctx, workspaceDir, c)
		if err != nil {
			return false, fmt.Sprintf("when: %s (error: %v)", c.Describe(), err)
		}
		if !ok {
			return false, fmt.Sprintf("when: %s", c.Describe())
		}
	}
	return true, ""
}

func evaluateCriterion(ctx context.Context, workspaceDir string, c puff.Criterion) (bool, error) {
	switch c.Kind {
	case puff.CriterionFileContains:
		path := c.Path
		if !filepath.IsAbs(path) {
			path = filepath.Join(workspaceDir, path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				return false, nil
			}
			return false, err
		}
		return bytes.Contains(data, []byte(c.Substr)), nil

	case puff.CriterionEnvSet:
		_, ok := os.LookupEnv(c.EnvVar)
		return ok, nil

	case puff.CriterionEnvEquals:
		v, ok := os.LookupEnv(c.EnvVar)
		return ok && v == c.EnvValue, nil

	case puff.CriterionCommandOK:
		cmd := exec.Command("sh", "-c", c.Command)
		return runProcess(ctx, cmd, nil) == nil, nil

	case puff.CriterionPortOpen:
		addr := fmt.Sprintf("%s:%d", c.Host, c.Port)
		dialer := net.Dialer{Timeout: 2 * time.Second}
		conn, err := dialer.DialContext(ctx, "tcp", addr)
		if err != nil {
			return false, nil // unreachable is "not met", not an error
		}
		_ = conn.Close()
		return true, nil

	default:
		return false, fmt.Errorf("unknown criterion kind %q", c.Kind)
	}
}

func edgeSatisfied(cond puff.EdgeCondition, upstream state.Status) bool {
	switch cond {
	case puff.OnAlways:
		return true
	case puff.OnFailureCond:
		return upstream.SatisfiesFailure()
	default: // OnSuccess
		return upstream.SatisfiesSuccess()
	}
}

// isExempt reports whether node should be allowed to run/finish
// during a halt: puffs whose readiness depends on failure or always
// conditions are the cleanup/notify puffs the halt design explicitly
// carves out.
func (d *Dispatcher) isExempt(node *graph.Node) bool {
	for _, e := range node.Edges {
		if e.EffectiveCondition() == puff.OnFailureCond || e.EffectiveCondition() == puff.OnAlways {
			return true
		}
	}
	return false
}

func (d *Dispatcher) resolveProfile(name string) *puff.Profile {
	if name == "" {
		p := d.Root.BaseProfile()
		return &p
	}
	if p, ok := d.Root.Profiles[name]; ok {
		return &p
	}
	p := d.Root.BaseProfile()
	return &p
}

func (d *Dispatcher) resolveRetries(p *puff.Puff) int {
	if p.Retries != nil {
		return *p.Retries
	}
	return d.Root.RetriesDefault
}

// execute runs one node's full attempt loop (with retries), then its
// self-handler if it ultimately failed, and records everything into
// Runtime State. It never returns an error — outcome is entirely
// reflected in state.PuffState.Status.
func (d *Dispatcher) execute(name string, node *graph.Node) {
	ps := d.State.Puffs[name]
	prof := d.resolveProfile(node.Puff.Profile)

	ctx := d.contextFor(node)
	cancelled := func(what string) {
		d.mu.Lock()
		ps.Status = state.Cancelled
		ps.Reason = cancelReason(ctx, what)
		ps.EndedAt = time.Now()
		d.mu.Unlock()
	}

	sem := d.pools[prof.Name]
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
	}
	if ctx.Err() != nil {
		cancelled("never dispatched")
		return
	}

	maxAttempts := ps.MaxRetries + 1
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		rec := state.Attempt{Attempt: attempt, StartedAt: time.Now()}
		killed, err := d.runSteps(ctx, name, node, prof, attempt)
		rec.EndedAt = time.Now()
		if killed {
			rec.Status = state.Cancelled
			d.mu.Lock()
			ps.Attempts = append(ps.Attempts, rec)
			d.mu.Unlock()
			cancelled("killed mid-execution")
			return
		}
		if err == nil {
			rec.Status = state.Success
			d.checkArtifacts(ps, node)
			d.mu.Lock()
			ps.Attempts = append(ps.Attempts, rec)
			ps.Status = state.Success
			ps.EndedAt = time.Now()
			d.mu.Unlock()
			return
		}
		rec.Status = state.Failed
		rec.Error = err.Error()
		d.mu.Lock()
		ps.Attempts = append(ps.Attempts, rec)
		d.mu.Unlock()
		lastErr = err
		if attempt < maxAttempts {
			select {
			case <-time.After(backoffFunc(attempt)):
			case <-ctx.Done():
				cancelled("stopped before a retry")
				return
			}
		}
	}

	// Exhausted retries. The puff stays Running until its handler and
	// artifact check are done, and the terminal status is the last
	// thing written: the dispatch loop acts on it immediately, by
	// blocking dependents or ending the run.
	finalStatus := state.Failed
	var handled *state.SelfHandlerResult
	if node.Puff.OnFailure != nil && d.runCtx.Err() == nil {
		d.runHandlerSteps(d.runCtx, name, node, prof)
		// A handler cut short by the run being cancelled can't claim
		// to have recovered anything.
		recovered := node.Puff.OnFailure.Recover && d.runCtx.Err() == nil
		handled = &state.SelfHandlerResult{Fired: true, Recovered: recovered}
		if handled.Recovered {
			finalStatus = state.Recovered
		}
	}
	d.checkArtifacts(ps, node)
	d.mu.Lock()
	ps.SelfHandler = handled
	ps.Status = finalStatus
	ps.EndedAt = time.Now()
	d.mu.Unlock()

	if finalStatus == state.Failed && d.Root.EffectiveOnFailure() == workspace.Halt {
		d.halt(errHalt)
	}
	_ = lastErr
}

// backoffFunc computes retry backoff; a package variable so tests can
// shrink it instead of eating real wall-clock time for every retry
// case.
var backoffFunc = func(attempt int) time.Duration {
	return time.Duration(attempt) * 2 * time.Second
}

// setContext derives the run's two cancellation scopes from ctx.
func (d *Dispatcher) setContext(ctx context.Context) {
	d.runCtx = ctx
	d.haltCtx, d.halt = context.WithCancelCause(ctx)
}

// contextFor returns the context node's steps run under: exempt puffs
// survive a halt, but nothing survives the run being cancelled.
func (d *Dispatcher) contextFor(node *graph.Node) context.Context {
	if d.isExempt(node) {
		return d.runCtx
	}
	return d.haltCtx
}

// cancelReason explains a Cancelled status: who cancelled, and what
// the puff was doing at the time.
func cancelReason(ctx context.Context, what string) string {
	if errors.Is(context.Cause(ctx), errHalt) {
		return "halt: " + what
	}
	return "run cancelled: " + what
}

// checkArtifacts records whether every declared artifact path exists.
// This is drift/audit information only — never enforcement, since
// Mushmellow doesn't own the isolation boundary that would let it
// block a write.
func (d *Dispatcher) checkArtifacts(ps *state.PuffState, node *graph.Node) {
	var results []state.ArtifactResult
	for _, a := range node.Puff.Artifacts {
		path := a.Path
		if !filepath.IsAbs(path) {
			path = filepath.Join(d.Root.Dir, path)
		}
		_, err := os.Stat(path)
		results = append(results, state.ArtifactResult{
			Path:   a.Path,
			Exists: err == nil,
		})
	}
	if len(results) == 0 {
		return
	}
	d.mu.Lock()
	ps.Artifacts = append(ps.Artifacts, results...)
	d.mu.Unlock()
}

// stepWriter returns where one puff's step output goes: its log
// buffer, plus a live copy to Output when that's set. Not safe for
// concurrent use, since logBuf isn't: runProcess feeds it stdout and
// stderr through a single pipe.
func (d *Dispatcher) stepWriter(logBuf *bytes.Buffer) io.Writer {
	if d.Output == nil {
		return logBuf
	}
	return io.MultiWriter(logBuf, &liveWriter{mu: &d.outputMu, w: d.Output})
}

// liveWriter serializes writes to a shared Output. Write errors are
// dropped on purpose: Output is presentation, and a caller's broken
// stream must not fail a puff or truncate its log.
type liveWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l *liveWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = l.w.Write(p)
	return len(p), nil
}

// runSteps executes every step of node in order. Returns
// cancelled=true if ctx ended before they all finished.
func (d *Dispatcher) runSteps(ctx context.Context, name string, node *graph.Node, prof *puff.Profile, attempt int) (cancelled bool, err error) {
	env := buildEnv(prof, node.Puff.BranchOverrides)
	dir := prof.Cwd
	if dir == "" {
		dir = d.Root.Dir
	}
	shell := prof.Shell
	if shell == "" {
		shell = "sh"
	}

	var logBuf bytes.Buffer
	defer d.writeLog(name, attempt, &logBuf)
	out := d.stepWriter(&logBuf)

	for _, step := range node.Puff.Steps {
		if ctx.Err() != nil {
			return true, nil
		}
		switch step.Kind {
		case puff.StepMessage:
			fmt.Fprintln(out, step.Message)

		case puff.StepShell:
			cmd := exec.Command(shell, "-c", step.Command)
			cmd.Env = env
			cmd.Dir = dir
			if err := runProcess(ctx, cmd, out); err != nil {
				if ctx.Err() != nil {
					return true, nil
				}
				return false, fmt.Errorf("step %q: %w", step.Command, err)
			}

		case puff.StepMember:
			if err := d.runMemberStep(ctx, name, step); err != nil {
				if ctx.Err() != nil {
					return true, nil
				}
				return false, err
			}
		}
	}
	return false, nil
}

// runHandlerSteps runs a puff's on_failure block. Best-effort: a
// failure inside the handler itself is logged, not further escalated
// — designing nested handler-of-a-handler failure is out of scope
// for v1 and flagged as such.
func (d *Dispatcher) runHandlerSteps(ctx context.Context, name string, node *graph.Node, prof *puff.Profile) {
	env := buildEnv(prof, node.Puff.BranchOverrides)
	dir := prof.Cwd
	if dir == "" {
		dir = d.Root.Dir
	}
	shell := prof.Shell
	if shell == "" {
		shell = "sh"
	}
	var logBuf bytes.Buffer
	out := d.stepWriter(&logBuf)
	for _, step := range node.Puff.OnFailure.Steps {
		switch step.Kind {
		case puff.StepMessage:
			fmt.Fprintln(out, step.Message)
		case puff.StepShell:
			cmd := exec.Command(shell, "-c", step.Command)
			cmd.Env = env
			cmd.Dir = dir
			_ = runProcess(ctx, cmd, out) // best-effort, see doc comment
		case puff.StepMember:
			_ = d.runMemberStep(ctx, name, step)
		}
	}
	d.writeLog(name+"-handler", 1, &logBuf)
}

// runMemberStep delegates blocking and synchronously into a member
// workspace's own dependency closure. Members are self-contained: a
// nested Dispatcher and its own Runtime State, referenced (not
// inlined) from the parent's PuffState.MemberCalls.
func (d *Dispatcher) runMemberStep(ctx context.Context, parentPuff string, step puff.Step) error {
	memberDir := filepath.Join(d.Root.Dir, step.Member)
	memberRootPath, err := workspace.FindMemberFile(memberDir)
	if err != nil {
		return fmt.Errorf("member %q: %w", step.Member, err)
	}

	memberRoot, err := workspace.ParseFile(memberRootPath)
	if err != nil {
		return fmt.Errorf("member %q: %w", step.Member, err)
	}
	memberRoot.IsMember = true

	memberGraph, err := graph.Build(memberRoot)
	if err != nil {
		return fmt.Errorf("member %q: building graph: %w", step.Member, err)
	}

	nested := New(memberRoot, memberGraph)
	if d.Output != nil {
		// Through d's own lock, since d's other puffs may be writing
		// to the same Output while the member runs.
		nested.Output = &liveWriter{mu: &d.outputMu, w: d.Output}
	}
	nestedState, err := nested.RunContext(ctx, step.MemberPuff)
	if err != nil {
		return fmt.Errorf("member %q::%q: %w", step.Member, step.MemberPuff, err)
	}

	finalStatus := nestedState.Puffs[step.MemberPuff].Status

	d.mu.Lock()
	if ps, ok := d.State.Puffs[parentPuff]; ok {
		ps.MemberCalls = append(ps.MemberCalls, state.MemberCallRef{
			Member: step.Member,
			Puff:   step.MemberPuff,
			RunID:  nestedState.RunID,
			Status: finalStatus,
		})
	}
	d.mu.Unlock()

	if finalStatus != state.Success && finalStatus != state.Recovered {
		return fmt.Errorf("member %q::%q ended in status %q", step.Member, step.MemberPuff, finalStatus)
	}
	return nil
}

func (d *Dispatcher) writeLog(name string, attempt int, buf *bytes.Buffer) {
	path := state.LogPath(d.Root.Dir, d.State.RunID, name, attempt)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	_ = os.WriteFile(path, buf.Bytes(), 0o644)
}

// buildEnv resolves a profile's effective environment: host env
// (unless InheritEnv is explicitly false) as the base, profile.Env
// overrides on top, then branch overrides (if any) on top of that.
func buildEnv(prof *puff.Profile, branchOverrides map[string]string) []string {
	merged := map[string]string{}
	if prof.InheritsEnv() {
		for _, kv := range os.Environ() {
			for i := 0; i < len(kv); i++ {
				if kv[i] == '=' {
					merged[kv[:i]] = kv[i+1:]
					break
				}
			}
		}
	}
	for k, v := range prof.Env {
		merged[k] = v
	}
	for k, v := range branchOverrides {
		merged[k] = v
	}
	out := make([]string, 0, len(merged))
	for k, v := range merged {
		out = append(out, k+"="+v)
	}
	return out
}
