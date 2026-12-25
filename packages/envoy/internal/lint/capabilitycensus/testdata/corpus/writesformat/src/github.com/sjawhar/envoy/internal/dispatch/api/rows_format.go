package api

import (
	"context"
	"encoding/json"
	"fmt"
)

// judgeFormats judges a step of POST /api/v2/writes/formats: it runs each form of the tree and
// answers the first error.
func (s *server) judgeFormats(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	if err := s.encodeStepStamp(step); err != nil {
		return nil, err
	}
	_ = s.labelStep(step)
	if err := s.noteStepJudged(step); err != nil {
		return nil, err
	}
	return nil, nil
}

// stepStamp is a step's audit stamp, which json.Marshal encodes through its MarshalJSON.
type stepStamp struct{ key string }

// A write on the pool in the MarshalJSON of a module type that a judge's json.Marshal runs.
// corpus: writes/json-marshal-module-writer
func (stamp stepStamp) MarshalJSON() ([]byte, error) {
	if _, err := sharedPool.Exec(context.Background(), `insert into step_stamps (stamped_at) values (now())`); err != nil {
		return nil, err
	}
	return json.Marshal(stamp.key)
}

// encodeStepStamp hands json.Marshal a stepStamp, whose MarshalJSON json runs.
// corpus+: writes/json-marshal-module-writer
func (s *server) encodeStepStamp(step ruleStep) error {
	_, err := json.Marshal(stepStamp{key: step.key})
	return err
}

// stepLabel is a step's label, which fmt formats through its String.
type stepLabel struct{ key string }

// A write on the pool in the String of a module type that a judge's fmt.Sprint runs.
// corpus: writes/fmt-sprint-module-writer
func (label stepLabel) String() string {
	_, _ = sharedPool.Exec(context.Background(), `insert into step_labels (labelled_at) values (now())`)
	return label.key
}

// labelStep hands fmt.Sprint a stepLabel, whose String fmt runs.
// corpus+: writes/fmt-sprint-module-writer
func (s *server) labelStep(step ruleStep) string {
	return fmt.Sprint(stepLabel{key: step.key})
}

// stepNotes is a step's note log, which fmt.Fprintf writes through its Write.
type stepNotes struct{ key string }

// A write on the pool in the Write of a module writer that a judge's fmt.Fprintf runs.
// corpus: writes/fprintf-module-writer
func (notes *stepNotes) Write(note []byte) (int, error) {
	if _, err := sharedPool.Exec(context.Background(), `insert into step_notes (noted_at) values (now())`); err != nil {
		return 0, err
	}
	return len(note), nil
}

// noteStepJudged hands fmt.Fprintf a stepNotes, whose Write fmt runs.
// corpus+: writes/fprintf-module-writer
func (s *server) noteStepJudged(step ruleStep) error {
	_, err := fmt.Fprintf(&stepNotes{key: step.key}, "step %s judged", step.key)
	return err
}
