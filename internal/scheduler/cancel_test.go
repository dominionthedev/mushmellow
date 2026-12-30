package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dominionthedev/mushmellow/internal/graph"
	"github.com/dominionthedev/mushmellow/internal/puff"
	"github.com/dominionthedev/mushmellow/internal/state"
	"github.com/dominionthedev/mushmellow/internal/workspace"
)

func TestHalt_StopsCommandsStartedByTheShell(t *testing.T) {
	// Regression test: halt signalled only the shell, so the sleep it
	// had started lived on, holding the output pipe and the run open.
	root := newTestRoot(t, map[string]puff.Puff{
		"bad":  {Profile: "wide", Steps: []puff.Step{shell("sleep 0.2; false")}},
		"long": {Profile: "wide", Steps: []puff.Step{shell("sleep 5; echo done")}},
		"last": {Steps: []puff.Step{shell("true")}, DependsOn: []puff.DependsOn{{Puff: "bad"}, {Puff: "long"}}},
	})
	root.OnFailure = workspace.Halt
	root.Profiles = map[string]puff.Profile{"wide": {Name: "wide", Pool: 2}}

	start := time.Now()
	r := buildAndRun(t, root, "last")
	if got := r.Puffs["long"].Status; got != state.Cancelled {
		t.Errorf("long: want cancelled, got %s", got)
	}
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("run took %s: the shell's child outlived the halt", took)
	}
}

func TestHalt_ReachesMemberCalls(t *testing.T) {
	start := time.Now()
	r, _ := runOnDisk(t, map[string]string{
		"mushmellow.yaml": `on_failure: halt
profiles: {wide: {pool: 2}}
puffs:
  bad: {profile: wide, steps: [{run: "sleep 0.2; false"}]}
  call: {profile: wide, steps: [{member: "sub::b"}]}
  last: {depends_on: [{puff: bad}, {puff: call}], steps: [{echo: hi}]}
`,
		"sub/sub.mushmellow.yaml": "puffs:\n  b:\n    steps:\n      - run: sleep 5; true\n",
	}, "last")
	call := r.Puffs["call"]
	if call.Status != state.Cancelled {
		t.Errorf("call: want cancelled, got %s", call.Status)
	}
	if len(call.MemberCalls) != 1 || call.MemberCalls[0].Status != state.Cancelled {
		t.Errorf("want one cancelled member call recorded, got %+v", call.MemberCalls)
	}
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("run took %s: halt did not reach the member", took)
	}
}

// runCancelled runs target and cancels it after delay, failing the
// test if the run doesn't come back promptly.
func runCancelled(t *testing.T, root *workspace.Root, target string, delay time.Duration) *state.Run {
	t.Helper()
	g, err := graph.Build(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), delay)
	defer cancel()
	start := time.Now()
	r, err := New(root, g).RunContext(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > delay+2*time.Second {
		t.Errorf("run took %s to stop", took)
	}
	return r
}

func shrinkKillGrace(t *testing.T) {
	orig := killGrace
	killGrace = 300 * time.Millisecond
	t.Cleanup(func() { killGrace = orig })
}

func TestCancel_StopsRunningAndDispatchesNothingNew(t *testing.T) {
	root := newTestRoot(t, map[string]puff.Puff{
		"first": {Steps: []puff.Step{shell("true")}},
		"long": {
			Steps:     []puff.Step{shell("sleep 10; true")},
			DependsOn: []puff.DependsOn{{Puff: "first"}},
			OnFailure: &puff.OnFailure{Steps: []puff.Step{shell("touch handler-ran")}},
		},
		"cleanup": {
			Steps:     []puff.Step{shell("touch cleanup-ran")},
			DependsOn: []puff.DependsOn{{Puff: "long", Condition: puff.OnAlways}},
		},
	})
	r := runCancelled(t, root, "cleanup", 300*time.Millisecond)

	for name, want := range map[string]state.Status{
		"first": state.Success, "long": state.Cancelled, "cleanup": state.Cancelled,
	} {
		if got := r.Puffs[name].Status; got != want {
			t.Errorf("%s: want %s, got %s", name, want, got)
		}
	}
	if got := r.Puffs["long"].Reason; got != "run cancelled: killed mid-execution" {
		t.Errorf("long: unexpected reason %q", got)
	}
	for _, f := range []string{"handler-ran", "cleanup-ran"} {
		if _, err := os.Stat(filepath.Join(root.Dir, f)); err == nil {
			t.Errorf("%s: nothing new may start after a cancel", f)
		}
	}
	saved, err := state.Load(root.Dir, r.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.EndedAt.IsZero() || saved.Puffs["long"].Status != state.Cancelled {
		t.Errorf("saved state should show a finished, cancelled run: %+v", saved)
	}
}

func TestCancel_KillsWhatIgnoresSIGTERM(t *testing.T) {
	shrinkKillGrace(t)
	root := newTestRoot(t, map[string]puff.Puff{
		"a": {Steps: []puff.Step{shell("trap '' TERM; echo started; sleep 10; sleep 10")}},
	})
	r := runCancelled(t, root, "a", 300*time.Millisecond)
	if got := r.Puffs["a"].Status; got != state.Cancelled {
		t.Errorf("want cancelled, got %s", got)
	}
	log, err := os.ReadFile(state.LogPath(root.Dir, r.RunID, "a", 1))
	if err != nil || !strings.Contains(string(log), "started") {
		t.Errorf("output from before the cancel should be logged, got %q (%v)", log, err)
	}
}

func TestCancel_NotHeldOpenByEscapedProcess(t *testing.T) {
	// A process in its own session is out of reach of the group kill
	// but still holds the output pipe. It must not hold up the run.
	if _, err := os.Stat("/usr/bin/setsid"); err != nil {
		t.Skip("needs setsid")
	}
	root := newTestRoot(t, map[string]puff.Puff{
		"a": {Steps: []puff.Step{shell("setsid sleep 4 & sleep 10")}},
	})
	r := runCancelled(t, root, "a", 300*time.Millisecond)
	if got := r.Puffs["a"].Status; got != state.Cancelled {
		t.Errorf("want cancelled, got %s", got)
	}
}

func TestCancel_DuringRetryBackoffAndPoolWait(t *testing.T) {
	retries := 1
	orig := backoffFunc
	backoffFunc = func(int) time.Duration { return 10 * time.Second }
	defer func() { backoffFunc = orig }()
	root := newTestRoot(t, map[string]puff.Puff{
		// Same profile with pool 1: one backs off holding the slot
		// while the other waits for it.
		"a":    {Retries: &retries, Steps: []puff.Step{shell("false")}},
		"b":    {Retries: &retries, Steps: []puff.Step{shell("false")}},
		"last": {Steps: []puff.Step{shell("true")}, DependsOn: []puff.DependsOn{{Puff: "a"}, {Puff: "b"}}},
	})
	r := runCancelled(t, root, "last", 300*time.Millisecond)
	for name, ps := range r.Puffs {
		if ps.Status != state.Cancelled {
			t.Errorf("%s: want cancelled, got %s", name, ps.Status)
		}
	}
}

func TestCancel_DuringWhenCommand(t *testing.T) {
	// An interrupted check is not an unmet one.
	root := newTestRoot(t, map[string]puff.Puff{
		"a": {
			When:  []puff.Criterion{{Kind: puff.CriterionCommandOK, Command: "sleep 10; true"}},
			Steps: []puff.Step{shell("true")},
		},
	})
	r := runCancelled(t, root, "a", 300*time.Millisecond)
	if got := r.Puffs["a"].Status; got != state.Cancelled {
		t.Errorf("want cancelled, got %s (%s)", got, r.Puffs["a"].Reason)
	}
}

func TestCancel_InterruptedHandlerDoesNotRecover(t *testing.T) {
	root := newTestRoot(t, map[string]puff.Puff{
		"a": {
			Steps:     []puff.Step{shell("false")},
			OnFailure: &puff.OnFailure{Recover: true, Steps: []puff.Step{shell("sleep 10; true")}},
		},
	})
	r := runCancelled(t, root, "a", 300*time.Millisecond)
	if a := r.Puffs["a"]; a.Status != state.Failed || a.SelfHandler == nil || a.SelfHandler.Recovered {
		t.Errorf("want failed with an unrecovered handler, got %s, %+v", a.Status, a.SelfHandler)
	}
}
