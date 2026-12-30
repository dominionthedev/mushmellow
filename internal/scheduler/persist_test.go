package scheduler

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dominionthedev/mushmellow/internal/graph"
	"github.com/dominionthedev/mushmellow/internal/puff"
	"github.com/dominionthedev/mushmellow/internal/state"
)

func TestRun_StateVisibleWhileRunning(t *testing.T) {
	// Before incremental persistence, state.json was written once,
	// after the whole graph finished: a reader mid-run saw nothing, and
	// a crash mid-run left no record at all. A poller reading the file
	// while a puff is in flight must see that puff as running - and
	// every read must parse, since writes are atomic (a torn read would
	// fail to unmarshal).
	root := newTestRoot(t, map[string]puff.Puff{
		"slow": {Steps: []puff.Step{shell("sleep 0.8")}},
	})
	g, err := graph.Build(root)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	done := make(chan *state.Run, 1)
	go func() {
		r, _ := New(root, g).Run("slow")
		done <- r
	}()

	seenRunning := false
	reads := 0
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !seenRunning {
		matches, _ := filepath.Glob(filepath.Join(root.Dir, ".mushmellow", "runs", "*", "state.json"))
		for _, m := range matches {
			data, err := os.ReadFile(m)
			if err != nil {
				continue // not created yet, or between rename steps
			}
			reads++
			var r state.Run
			if err := json.Unmarshal(data, &r); err != nil {
				t.Fatalf("torn read of state.json (write not atomic): %v", err)
			}
			if ps := r.Puffs["slow"]; ps != nil && ps.Status == state.Running {
				seenRunning = true
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	final := <-done
	if !seenRunning {
		t.Fatalf("never saw slow as running in state.json (%d successful reads) - state is not persisted mid-run", reads)
	}
	if final.Puffs["slow"].Status != state.Success {
		t.Fatalf("want success, got %s", final.Puffs["slow"].Status)
	}
}

func TestRun_StaysRunningUntilHandlerFinishes(t *testing.T) {
	// Regression test: a puff was marked failed before its
	// self-handler ran. If another puff finished in that window,
	// dependents were blocked by a failure that was about to be
	// recovered, and Run returned with the handler still going.
	root := newTestRoot(t, map[string]puff.Puff{
		"a": {
			Steps:     []puff.Step{shell("false")},
			OnFailure: &puff.OnFailure{Recover: true, Steps: []puff.Step{shell("sleep 0.5")}},
			Artifacts: []puff.ArtifactDecl{{Path: "missing"}},
		},
		"other": {Profile: "wide", Steps: []puff.Step{shell("sleep 0.1")}},
		"last":  {Profile: "wide", Steps: []puff.Step{shell("true")}, DependsOn: []puff.DependsOn{{Puff: "a"}, {Puff: "other"}}},
	})
	root.Profiles = map[string]puff.Profile{"wide": {Name: "wide", Pool: 2}}
	r := buildAndRun(t, root, "last")

	a := r.Puffs["a"]
	if a.Status != state.Recovered {
		t.Errorf("a: want recovered, got %s", a.Status)
	}
	if a.SelfHandler == nil || len(a.Artifacts) != 1 || a.EndedAt.IsZero() {
		t.Errorf("a: record is incomplete when Run returns: %+v", a)
	}
	if got := r.Puffs["last"].Status; got != state.Success {
		t.Errorf("last: want success (a recovered), got %s", got)
	}
}
