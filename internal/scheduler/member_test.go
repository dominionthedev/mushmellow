package scheduler

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dominionthedev/mushmellow/internal/graph"
	"github.com/dominionthedev/mushmellow/internal/state"
	"github.com/dominionthedev/mushmellow/internal/workspace"
)

// runOnDisk writes files (path -> content) into a temp workspace,
// parses its mushmellow.yaml for real, and runs target.
func runOnDisk(t *testing.T, files map[string]string, target string) (*state.Run, string) {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	root, err := workspace.ParseFile(filepath.Join(dir, "mushmellow.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	g, err := graph.Build(root)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	d := New(root, g)
	d.Output = &buf
	r, err := d.Run(target)
	if err != nil {
		t.Fatal(err)
	}
	return r, buf.String()
}

const parentCallingMember = `puffs:
  a:
    steps:
      - member: sub::b
  b:
    steps:
      - echo: parent b
`

func TestRun_Member_ResolvesToMemberNotParent(t *testing.T) {
	// Regression test: the lookup walked upward from the member's
	// folder, so with a real parent mushmellow.yaml on disk it always
	// found the parent and ran the parent's puff of the same name.
	member := "puffs:\n  b:\n    steps:\n      - echo: member b\n"
	for _, file := range []string{"sub/sub.mushmellow.yaml", "sub/sub.mushmellow.yml", "sub/mushmellow.yaml"} {
		t.Run(file, func(t *testing.T) {
			r, out := runOnDisk(t, map[string]string{"mushmellow.yaml": parentCallingMember, file: member}, "a")
			if r.Puffs["a"].Status != state.Success {
				t.Fatalf("want success, got %s: %+v", r.Puffs["a"].Status, r.Puffs["a"].Attempts)
			}
			if !strings.Contains(out, "member b") || strings.Contains(out, "parent b") {
				t.Errorf("want the member's b to run, got output: %q", out)
			}
		})
	}
}

func TestRun_Member_MissingFileFails(t *testing.T) {
	// A folder with no member file must fail the step, not fall back
	// to the enclosing workspace.
	r, out := runOnDisk(t, map[string]string{"mushmellow.yaml": parentCallingMember, "sub/README": "x"}, "a")
	if r.Puffs["a"].Status != state.Failed {
		t.Errorf("want failed, got %s", r.Puffs["a"].Status)
	}
	if strings.Contains(out, "parent b") {
		t.Errorf("must not run the parent's puff, got output: %q", out)
	}
}
