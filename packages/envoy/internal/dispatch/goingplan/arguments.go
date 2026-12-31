package goingplan

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

func decodeArguments(raw json.RawMessage) (goingtools.Arguments, error) {
	args, err := goingtools.DecodeArguments(raw)
	if err != nil {
		return nil, refusal("arguments must be one JSON object")
	}
	return args, nil
}
