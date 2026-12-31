package goingplan

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestArgumentDecoderKeepsSyntaxAndDepthRefusals(t *testing.T) {
	t.Parallel()
	for _, input := range []string{`null`, `[]`, `{`, `{"a":[1,]}`, `{"a":}`, `{} true`, `{"a":` + strings.Repeat("[", 11000) + "0" + strings.Repeat("]", 11000) + "}"} {
		if _, err := decodeArguments(json.RawMessage(input)); err == nil || err.Error() != "arguments must be one JSON object" {
			t.Errorf("input length %d: %v", len(input), err)
		}
	}
}
