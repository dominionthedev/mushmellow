//go:build !unix

package scheduler

import (
	"os/exec"
	"time"
)

func isolateProcess(*exec.Cmd) {}

// stopProcess kills only cmd itself: there are no process groups or
// SIGTERM to rely on here, so its children are not reached.
func stopProcess(cmd *exec.Cmd, _ time.Duration) { _ = cmd.Process.Kill() }
