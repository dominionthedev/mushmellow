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

// slowWriter stalls whoever writes to it, without any I/O.
type slowWriter struct{}

func (slowWriter) Write(p []byte) (int, error) {
	time.Sleep(600 * time.Millisecond)
	return len(p), nil
}

func TestRun_FinalSave_HoldsLockWhilePuffStillWriting(t *testing.T) {
	// A puff's status goes terminal before its self-handler and
	// artifact check finish, so Run can reach its final save while
	// that goroutine is still updating the puff's state. The final
	// save must marshal under the same lock as every other one; -race
	// reports it if it doesn't.
	//
	// The handler is slowed through Output, not a shell sleep: the
	// race detector orders any write syscall before a later read, so
	// reading a shell's pipe after the save would hide the race.
	root := newTestRoot(t, map[string]puff.Puff{
		"a": {
			Steps:     []puff.Step{shell("false")},
			OnFailure: &puff.OnFailure{Steps: []puff.Step{{Kind: puff.StepMessage, Message: "cleaning up"}}},
		},
		"slow": {Profile: "other", Steps: []puff.Step{shell("sleep 0.2")}},
		"last": {Steps: []puff.Step{shell("true")}, DependsOn: []puff.DependsOn{{Puff: "a"}, {Puff: "slow"}}},
	})
	root.Profiles = map[string]puff.Profile{"other": {Name: "other", Pool: 1}}
	g, err := graph.Build(root)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	d := New(root, g)
	d.Output = slowWriter{}
	if _, err := d.Run("last"); err != nil {
		t.Fatal(err)
	}

	// Let a's goroutine finish: its last write is what -race compares
	// with the save, and TempDir must not be removed under it. Watch
	// the handler's log rather than d.State - taking d.mu here would
	// order the two accesses and hide the race.
	log := state.LogPath(root.Dir, d.State.RunID, "a-handler", 1)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(log); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a's handler never finished")
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
}
