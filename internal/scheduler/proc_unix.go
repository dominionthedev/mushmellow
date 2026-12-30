//go:build unix

package scheduler

import (
	"os/exec"
	"syscall"
	"time"
)

// isolateProcess puts cmd in its own session, so that it and
// everything it starts form one process group that can be signalled
// together. A new session rather than only a new group: a background
// group that reads the terminal (a password prompt) is suspended by
// the kernel and would hang the run, while without a terminal the
// prompt fails right away.
func isolateProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// stopProcess sends SIGTERM to cmd's process group, then SIGKILL to
// whatever is left of it after grace.
func stopProcess(cmd *exec.Cmd, grace time.Duration) {
	group := -cmd.Process.Pid
	_ = syscall.Kill(group, syscall.SIGTERM)
	for deadline := time.Now().Add(grace); time.Now().Before(deadline); {
		if syscall.Kill(group, 0) != nil {
			return // nothing left to signal
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = syscall.Kill(group, syscall.SIGKILL)
}
