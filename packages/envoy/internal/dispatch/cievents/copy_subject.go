package cievents

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/contracts"
)

// CICopySubject is the subject of the GitHub lane's raw copy of a CI delivery of event from the
// repository owner/repo, notifications.github.<owner>.<repo>.ci.<event>.<token>, where token is the
// delivery's action, or a status's state: each name one subject token as the GitHub lane makes them
// (contracts.SanitizeSubjectSegment). It is the form of the listener's contracts.GithubCICopySubject
// (INFRA-3663/ci-on-github-lane), which this build does not have yet; that function replaces this one
// once it lands.
func CICopySubject(owner, repo, event, token string) string {
	return contracts.GithubSubject(owner, repo, "ci."+contracts.SanitizeSubjectSegment(event)+"."+contracts.SanitizeSubjectSegment(token))
}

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
