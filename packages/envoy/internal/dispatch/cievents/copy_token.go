package cievents

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/contracts"
)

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
