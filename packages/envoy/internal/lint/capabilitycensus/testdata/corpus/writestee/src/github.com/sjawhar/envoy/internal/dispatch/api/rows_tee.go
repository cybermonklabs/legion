package api

import (
	"context"
	"io"
	"strings"
	"time"
)

// judgeCopies judges a step of POST /api/v2/writes/copies: it reads the step's key through a tee,
// and reads the deadline of a context of the module.
func (s *server) judgeCopies(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	if err := readStepThroughTee(step); err != nil {
		return nil, err
	}
	_ = readStepDeadline(ctx)
	return nil, nil
}

// stepCopy is a step's copy, which a tee writes what it reads into.
type stepCopy struct{ key string }

// A write on the pool in the Write of a module writer that io.TeeReader keeps, which a read of
// what it answers runs.
// corpus: writes/tee-writer-under-readall
func (copied *stepCopy) Write(p []byte) (int, error) {
	if _, err := sharedPool.Exec(context.Background(), `insert into step_copies (copied_at) values (now())`); err != nil {
		return 0, err
	}
	return len(p), nil
}

// readStepThroughTee reads the step's key to its end through a tee into a stepCopy.
// corpus+: writes/tee-writer-under-readall
func readStepThroughTee(step ruleStep) error {
	_, err := io.ReadAll(io.TeeReader(strings.NewReader(step.key), &stepCopy{key: step.key}))
	return err
}

// stepDeadline is a context whose deadline a step sets, which records each read of it.
type stepDeadline struct{ context.Context }

// A write on the pool in the Deadline of a module context, which a call of a context's Deadline
// runs.
// corpus: writes/context-method-module-writes
func (deadline stepDeadline) Deadline() (time.Time, bool) {
	_, _ = sharedPool.Exec(context.Background(), `insert into step_deadline_reads (read_at) values (now())`)
	return time.Time{}, false
}

// readStepDeadline reads the deadline of a stepDeadline through its context.Context.
// corpus+: writes/context-method-module-writes
func readStepDeadline(ctx context.Context) bool {
	var held context.Context = stepDeadline{Context: ctx}
	_, set := held.Deadline()
	return set
}
