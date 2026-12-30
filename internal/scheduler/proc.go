package scheduler

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"
)

// killGrace is how long a cancelled command gets between SIGTERM and
// SIGKILL. Deliberately short - cancelling means "stop now", not
// "wind down". A variable so tests can shrink it.
var killGrace = 3 * time.Second

// drainGrace is how long to keep reading output already in the pipe
// once a cancelled command's processes are gone.
const drainGrace = 100 * time.Millisecond

// runProcess runs cmd to completion, copying its stdout and stderr to
// out (discarded when nil). If ctx is cancelled first, everything cmd
// started is stopped, not only cmd itself: a shell's children outlive
// the shell when only the shell is signalled.
//
// It returns within about killGrace of a cancellation. That's why it
// owns the output pipe instead of leaving it to exec.Cmd, whose Wait
// blocks for as long as any process holds the pipe open, including one
// that moved itself out of reach (its own session).
func runProcess(ctx context.Context, cmd *exec.Cmd, out io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	isolateProcess(cmd)

	copied := make(chan struct{})
	var pr *os.File
	if out == nil {
		close(copied)
	} else {
		r, w, err := os.Pipe()
		if err != nil {
			return fmt.Errorf("creating output pipe: %w", err)
		}
		defer r.Close()
		defer w.Close() // no-op after the explicit close below
		pr = r
		cmd.Stdout, cmd.Stderr = w, w
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("starting: %w", err)
	}
	if out != nil {
		// The child has its own copy; ours would keep the pipe open.
		_ = cmd.Stdout.(*os.File).Close()
		go func() {
			defer close(copied)
			_, _ = io.Copy(out, pr)
		}()
	}

	finished := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		select {
		case <-finished:
		case <-ctx.Done():
			stopProcess(cmd, killGrace)
		}
	}()

	waitErr := cmd.Wait()
	select {
	case <-copied:
	case <-ctx.Done():
		<-stopped
		if pr.SetReadDeadline(time.Now().Add(drainGrace)) != nil {
			_ = pr.Close()
		}
		<-copied
	}
	close(finished)
	<-stopped
	return waitErr
}
