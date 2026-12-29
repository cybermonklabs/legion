package cievents

import (
	"encoding/json"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

// copyToken is the last token of event's copy subject from its body as GitHub sent it: a status's
// state, and every other event's action; "" where the body names none.
func copyToken(event string, body []byte) string {
	var named struct {
		Action string `json:"action"`
		State  string `json:"state"`
	}
	_ = json.Unmarshal(body, &named)
	if event == contracts.GithubStatusKind {
		return named.State
	}
	return named.Action
}
