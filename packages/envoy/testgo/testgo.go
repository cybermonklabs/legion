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

func Output(cmd *exec.Cmd) ([]byte, error) {
	if cmd.Stdout != nil {
		return nil, errors.New("testgo.Output: cmd.Stdout is set, and Output returns standard output itself")
	}
	if cmd.Stderr != nil {
		return nil, errors.New("testgo.Output: cmd.Stderr is set, and Output writes standard error to this process's itself")
	}
	var stdout bytes.Buffer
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
