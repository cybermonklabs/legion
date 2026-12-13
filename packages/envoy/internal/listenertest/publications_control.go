package listenertest

import (
	"encoding/json"
	"net/http"
	"testing"
)

// PublicationCommand selects an observation-build operation on the real producer.
// Key names an active HTTP request's idempotency key. Subject and Sequence name
// a native stored frame; no acknowledgement or accounting result is supplied.
type PublicationCommand struct {
	Action   string `json:"action"`
	Key      string `json:"key,omitempty"`
	Subject  string `json:"subject,omitempty"`
	Sequence uint64 `json:"sequence,omitempty"`
	Role     string `json:"role,omitempty"`
	Holder   string `json:"holder,omitempty"`
}

// PublicationResult contains only the native operation's returned result.
type PublicationResult struct {
	Withdrawn  bool   `json:"withdrawn,omitempty"`
	Sequence   uint64 `json:"sequence,omitempty"`
	Duplicate  bool   `json:"duplicate,omitempty"`
	StreamFull bool   `json:"stream_full,omitempty"`
	Error      string `json:"error,omitempty"`
}

func (c *Control) Publication(t testing.TB, command PublicationCommand) PublicationResult {
	t.Helper()
	body, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	var result PublicationResult
	c.call(t, http.MethodPost, "/test/publications", body, http.StatusOK, &result)
	return result
}

// EventPublicationContextEnded fences cancellation of the actual producer request.
const EventPublicationContextEnded = "publication-context-ended"
