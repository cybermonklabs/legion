package api

import (
	"context"
	"encoding/gob"
)

// judgeSlice judges a step of POST /api/v2/writes/slice: it encodes the step's key into the step
// frames.
func (s *server) judgeSlice(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	if err := encodeStepFrame(step); err != nil {
		return nil, err
	}
	return nil, nil
}

// stepFrames are the frames a gob encoder of steps writes into, which records each write.
type stepFrames struct{}

// A write on the pool in the Write of a module writer a gob encoder holds in its slice of writers,
// which the encoder's Encode writes what it encodes into; no entry of methodsRun narrows the call.
// corpus: writes/slice-of-module-writers
func (frames *stepFrames) Write(p []byte) (int, error) {
	if _, err := sharedPool.Exec(context.Background(), `insert into step_frames (written_at) values (now())`); err != nil {
		return 0, err
	}
	return len(p), nil
}

// stepGob is the gob encoder of steps, made over the step frames as the package starts.
var stepGob = gob.NewEncoder(&stepFrames{})

// encodeStepFrame encodes the step's key with stepGob.
// corpus+: writes/slice-of-module-writers
func encodeStepFrame(step ruleStep) error {
	return stepGob.Encode(step.key)
}
