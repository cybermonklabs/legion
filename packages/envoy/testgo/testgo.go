// Package testgo runs a go command a test starts, so that what go writes on its standard error
// reaches the test's output as go writes it. A go command whose output a test only buffers shows
// nothing until it returns, and a module download that stalls into the test's timeout never
// returns: the timeout's panic loses the buffer, and the log does not name the download.
//
// It is an ordinary package rather than a _test.go file so every test package can import it, and
// the helpers that build or list for a test (internal/cmdtest's runBuild, the daemon's testbuild
// and testtypes) too; Go cannot share test-only code across packages. It is public so that a
// module outside github.com/sjawhar/envoy (packages/daemon) runs its go commands through this one
// helper: Go's internal-package rule keeps that module from importing an internal package of this
// one.
package testgo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
)

// Output runs cmd, a go command a test starts, and returns its standard output. go's standard
// error goes to this process's as go writes it. cmd.Stdout and cmd.Stderr must be unset. When go
// fails, the error names the command and carries what go wrote on both streams, as each arrived.
func Output(cmd *exec.Cmd) ([]byte, error) {
	if cmd.Stdout != nil {
		return nil, errors.New("testgo.Output: cmd.Stdout is set, and Output returns standard output itself")
	}
	if cmd.Stderr != nil {
		return nil, errors.New("testgo.Output: cmd.Stderr is set, and Output writes standard error to this process's itself")
	}
	var stdout bytes.Buffer
	// Both of go's streams, which exec copies on two goroutines.
	output := &lockedBuffer{}
	cmd.Stdout, cmd.Stderr = io.MultiWriter(&stdout, output), io.MultiWriter(os.Stderr, output)
	if err := cmd.Run(); err != nil {
		return stdout.Bytes(), fmt.Errorf("%s: %w\n%s", cmd.String(), err, output.String())
	}
	return stdout.Bytes(), nil
}

// OutputWithin runs cmd, a go command exec.CommandContext made with ctx, as Output does, and
// reports whether ctx had ended once go exited. A run that ctx ended always has an error for the
// caller's message to carry: go's own, or, where go exited 0 as ctx ended, one that names the
// command and carries its standard output.
func OutputWithin(ctx context.Context, cmd *exec.Cmd) (out []byte, ended bool, err error) {
	out, err = Output(cmd)
	if ctx.Err() == nil {
		return out, false, err
	}
	if err == nil {
		err = fmt.Errorf("%s exited 0; its standard output:\n%s", cmd, out)
	}
	return out, true, err
}

// lockedBuffer is a bytes.Buffer that two goroutines write at once.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
