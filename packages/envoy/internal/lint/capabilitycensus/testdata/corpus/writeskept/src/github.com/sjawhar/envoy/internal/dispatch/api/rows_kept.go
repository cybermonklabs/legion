package api

import (
	"bufio"
	"context"
)

// judgeKept judges a step of POST /api/v2/writes/kept: it buffers the step's key and flushes the
// buffer into the step spool.
func (s *server) judgeKept(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	if err := spoolStep(step); err != nil {
		return nil, err
	}
	return nil, nil
}

// stepSpool is the spool a buffer of steps flushes into, which records each write.
type stepSpool struct{}

// A write on the pool in the Write of a module writer a bufio.Writer was made over as the package
// starts, which the buffer's Flush writes what it holds into; no entry of methodsRun narrows the
// call.
// corpus: writes/bufio-writer-made-earlier
func (spool *stepSpool) Write(p []byte) (int, error) {
	if _, err := sharedPool.Exec(context.Background(), `insert into step_spools (written_at) values (now())`); err != nil {
		return 0, err
	}
	return len(p), nil
}

// stepBuffer is the buffer of steps, made over the step spool as the package starts.
var stepBuffer = bufio.NewWriter(&stepSpool{})

// spoolStep buffers the step's key in stepBuffer and flushes it.
// corpus+: writes/bufio-writer-made-earlier
func spoolStep(step ruleStep) error {
	if _, err := stepBuffer.WriteString(step.key); err != nil {
		return err
	}
	return stepBuffer.Flush()
}
