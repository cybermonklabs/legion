package api

import (
	"bytes"
	"context"
	"encoding/gob"
)

// judgeBoxed judges a step of POST /api/v2/writes/boxed: it encodes the step's tag in a map of
// values.
func (s *server) judgeBoxed(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	if _, err := encodeStepTags(step); err != nil {
		return nil, err
	}
	return nil, nil
}

// stepTag is a step's tag, which gob encodes through its GobEncode and which records each encoding.
type stepTag struct{ key string }

// A write on the pool in the GobEncode of a value of the module that no function converts to an
// interface with methods, held in a map[string]any that gob.Encoder.Encode is handed, which encodes
// each value of the map through its GobEncode; no entry of methodsRun narrows the call.
// corpus: writes/map-of-any-module-value
func (tag stepTag) GobEncode() ([]byte, error) {
	if _, err := sharedPool.Exec(context.Background(), `insert into step_tags (encoded_at) values (now())`); err != nil {
		return nil, err
	}
	return []byte(tag.key), nil
}

// encodeStepTags encodes a map of the step's tag with gob.
// corpus+: writes/map-of-any-module-value
func encodeStepTags(step ruleStep) ([]byte, error) {
	var encoded bytes.Buffer
	err := gob.NewEncoder(&encoded).Encode(map[string]any{"tag": stepTag{key: step.key}})
	return encoded.Bytes(), err
}
