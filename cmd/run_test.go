package cmd

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/dominionthedev/mushmellow/internal/state"
)

// captureStdout returns everything fn writes to the process's real
// stdout, which is what a tool piping from mushmellow would see.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = orig }()

	done := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(r)
		done <- string(data)
	}()
	fn()
	_ = w.Close()
	return <-done
}

func TestRun_JSON_WithBranch_StdoutIsOneObject(t *testing.T) {
	// --branch announces the variant it created with a plain print,
	// which must not end up ahead of the JSON.
	dir := t.TempDir()
	yaml := "puffs:\n  a:\n    steps:\n      - echo: hello\n      - run: echo from shell\n"
	if err := os.WriteFile(filepath.Join(dir, "mushmellow.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(orig) }()

	rootCmd.SetArgs([]string{"run", "a", "--json", "--branch", "KEY=v"})
	defer rootCmd.SetArgs(nil)
	var runErr error
	out := captureStdout(t, func() { runErr = rootCmd.Execute() })
	if runErr != nil {
		t.Fatal(runErr)
	}

	var got state.Run
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("stdout is not exactly one JSON object: %v\n%s", err, out)
	}
	if ps := got.Puffs[got.InvokedPuff]; got.InvokedPuff == "a" || ps == nil || ps.Status != state.Success {
		t.Errorf("want the branched variant invoked and successful, got %q: %+v", got.InvokedPuff, ps)
	}
}
