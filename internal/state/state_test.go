package state

import (
	"os"
	"path/filepath"
	"testing"
)

// TestNewRunID_NoCollisions is a regression test for a real bug: the
// original implementation took the leading hex digits of
// time.Now().UnixNano(), which are the least likely to differ between
// calls microseconds apart. Two runs invoked back to back produced
// the same run ID. This test calls NewRunID in a tight loop -
// deliberately worse than real-world spacing - and fails if any two
// collide.
func TestNewRunID_NoCollisions(t *testing.T) {
	seen := make(map[string]bool)
	const n = 10000
	for i := 0; i < n; i++ {
		id := NewRunID()
		if seen[id] {
			t.Fatalf("collision on run id %q after %d iterations", id, i)
		}
		seen[id] = true
	}
}

func TestSave_AtomicLeavesNoTempFiles(t *testing.T) {
	dir := t.TempDir()
	r := &Run{RunID: "abc123", Puffs: map[string]*PuffState{"a": {Status: Pending}}}

	// Several overwrites, as incremental persistence does.
	for _, st := range []Status{Pending, Running, Success} {
		r.Puffs["a"].Status = st
		if err := r.Save(dir); err != nil {
			t.Fatalf("Save(%s): %v", st, err)
		}
	}

	entries, err := os.ReadDir(filepath.Join(dir, ".mushmellow", "runs", "abc123"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "state.json" {
			t.Errorf("unexpected leftover file %q - temp files must be renamed or removed", e.Name())
		}
	}

	got, err := Load(dir, "abc123")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Puffs["a"].Status != Success {
		t.Fatalf("want last written status success, got %s", got.Puffs["a"].Status)
	}
}
