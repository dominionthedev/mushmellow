//go:build unix

package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/dominionthedev/mushmellow/internal/state"
)

// TestMain lets the test binary stand in for the mushmellow binary, so
// a test can send signals to a real process.
func TestMain(m *testing.M) {
	if os.Getenv("MUSHMELLOW_TEST_AS_CLI") == "1" {
		Execute()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestRun_Interrupt_ReportsCancelledRun(t *testing.T) {
	dir := t.TempDir()
	yaml := "puffs:\n  a:\n    steps:\n      - run: touch started; sleep 10; true\n"
	if err := os.WriteFile(filepath.Join(dir, "mushmellow.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	c := exec.Command(os.Args[0], "run", "a", "--json")
	c.Env = append(os.Environ(), "MUSHMELLOW_TEST_AS_CLI=1")
	c.Dir = dir
	var out bytes.Buffer
	c.Stdout = &out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = c.Process.Kill()
			t.Fatal("puff never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := c.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	_ = c.Wait()
	if ws := c.ProcessState.Sys().(syscall.WaitStatus); ws.Signaled() || ws.ExitStatus() != 1 {
		t.Errorf("want a normal exit with code 1, got %v", c.ProcessState)
	}

	var got state.Run
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("stdout is not one JSON object: %v\n%s", err, out.String())
	}
	if ps := got.Puffs["a"]; ps == nil || ps.Status != state.Cancelled || got.EndedAt.IsZero() {
		t.Errorf("want a finished run with a cancelled, got %s", out.String())
	}
}
