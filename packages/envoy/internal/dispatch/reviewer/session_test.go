package reviewer

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
)

func TestTwoDefinesOfOneRecordNameOneSessionToTheGateway(t *testing.T) {
	first, second := defineWordsRequest(t, "MARK-WORDS"), defineWordsRequest(t, "MARK-OTHER-WORDS")
	if a, b := gatewaySession(t, first), gatewaySession(t, second); a == "" || a != b {
		t.Errorf("the two Defines of one record name the gateway sessions %q and %q, want one session, not empty", a, b)
	}
}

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
