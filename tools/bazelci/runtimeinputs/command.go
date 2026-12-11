package runtimeinputs

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"
)

const commandTimeout = 10 * time.Second

var errInspectionTimeout = errors.New("runtime input inspection timed out")
var errInspection = errors.New("could not inspect a required runtime input")

// command bounds every external inspection, including waiting for inherited output pipes.
// Callers never expose command arguments, captured output or exec errors to the environment log.
func command(dir string, env []string, name string, args ...string) ([]byte, []byte, error) {
	return commandWithin(commandTimeout, dir, env, name, args...)
}

func commandWithin(timeout time.Duration, dir string, env []string, name string, args ...string) ([]byte, []byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env = dir, env
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		stdout.Close()
		return nil, nil, err
	}
	defer stdout.Close()
	defer stderr.Close()
	// A descendant may inherit a pipe after its parent exits. Close both at the same
	// deadline instead of adding another wait after CommandContext kills the parent.
	stop := context.AfterFunc(ctx, func() { stdout.Close(); stderr.Close() })
	defer stop()
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	var out, diagnostic bytes.Buffer
	done := make(chan error, 2)
	go func() { _, err := out.ReadFrom(stdout); done <- err }()
	go func() { _, err := diagnostic.ReadFrom(stderr); done <- err }()
	first, second := <-done, <-done
	err = cmd.Wait()
	if ctx.Err() != nil {
		err = ctx.Err()
	} else if err == nil {
		if first != nil {
			err = first
		} else {
			err = second
		}
	}
	return out.Bytes(), diagnostic.Bytes(), err
}

type inspectionFailure struct{ cause error }

func (e *inspectionFailure) Error() string {
	if errors.Is(e.cause, context.DeadlineExceeded) || errors.Is(e.cause, exec.ErrWaitDelay) || errors.Is(e.cause, errInspectionTimeout) {
		return errInspectionTimeout.Error()
	}
	return errInspection.Error()
}

func (e *inspectionFailure) Unwrap() error { return e.cause }

func inspectionError(err error) error { return &inspectionFailure{cause: err} }

func environmentWith(key, value string) []string {
	env := os.Environ()
	prefix := key + "="
	for i, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			env[i] = prefix + value
			return env
		}
	}
	return append(env, prefix+value)
}
