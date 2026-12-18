package reviewer

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
)

// The model gateway serves claude-opus-5-5 from two Anthropic organizations, and each keeps a
// prompt cache of its own. It pins a request to one organization by the session the request names
// (agent-infra model-gateway/litellm/ossv_session_log.py, OssvSessionPin: "A request with no session
// id is neither pinned nor weighted: the router chooses among all the deployments"). So two calls
// about one record share the record's cached part only where both name one session. Two Defines of
// one record must name the same, non-empty session: Anthropic's metadata.user_id, or LiteLLM's
// x-litellm-session-id header. Measured at 10d89fe4 through the gateway, two Defines on one ask,
// the record part byte for byte the same in both requests (Accept10285, run
// 20261218T061956Z-10d89fe4aa15-b0d4): in the 3 of 6 pairs one organization served, the second
// read the record from the cache (24,384 tokens); in the 3 pairs the organizations split, it read
// the system prompt alone (6,654) and wrote the record's 17,767 again.
func TestTwoDefinesOfOneRecordNameOneSessionToTheGateway(t *testing.T) {
	first, second := defineWordsRequest(t, "MARK-WORDS"), defineWordsRequest(t, "MARK-OTHER-WORDS")
	if a, b := gatewaySession(t, first), gatewaySession(t, second); a == "" || a != b {
		t.Errorf("the two Defines of one record name the gateway sessions %q and %q, want one session, not empty", a, b)
	}
}

// defineWordsRequest is the one request a Define of words in markerRecord makes on an Anthropic
// stand-in that defines exactly those words.
func defineWordsRequest(t *testing.T, words string) modeltest.Request {
	t.Helper()
	reply := fmt.Sprintf(`{"definitions":[{"words":%q,"meaning":"A marker.","links":[]}]}`, words)
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: reply}})
	if _, err := Define(t.Context(), anthropicModel(stand.URL, "definer"), []RuleSet{RuleNoslop, RuleReaderWords},
		markerRecord(), []string{words}, Answer{}, nil); err != nil {
		t.Fatal(err)
	}
	requests := stand.Requests()
	if len(requests) != 1 {
		t.Fatalf("the stand-in got %d requests, want 1", len(requests))
	}
	return requests[0]
}

// gatewaySession is the session a request names to the gateway: its x-litellm-session-id header,
// else its body's metadata.user_id, "" for none.
func gatewaySession(t *testing.T, request modeltest.Request) string {
	t.Helper()
	if id := request.Header.Get("X-Litellm-Session-Id"); id != "" {
		return id
	}
	var body struct {
		Metadata struct {
			UserID string `json:"user_id"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(request.Body, &body); err != nil {
		t.Fatalf("read the request body: %v", err)
	}
	return body.Metadata.UserID
}
