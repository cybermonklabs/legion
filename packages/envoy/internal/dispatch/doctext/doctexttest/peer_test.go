package doctexttest_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestThePeerAnswersEachRequestInTurn(t *testing.T) {
	t.Parallel()
	peer := doctexttest.StartPeer(t)
	first := peerTexts(t, peer, `{"texts": {"from": 1, "count": 8}}`)
	if _, err := peer.Call(t.Context(), []byte(`{"unknown": 1}`)); err == nil {
		t.Error("a request that the script does not know got an answer")
	}
	if _, err := peer.Call(t.Context(), []byte("no JSON")); err == nil {
		t.Error("a request that is no JSON got an answer")
	}
	again := peerTexts(t, peer, `{"texts": {"from": 5, "count": 4}}`)
	for index, text := range again {
		if text != first[index+4] {
			t.Errorf("text %d is %q in one answer and %q in the other", index+5, first[index+4], text)
		}
	}
	read := []byte(`{"op": "read-pieces", "pieces": [{"markdown": "One", "source": "sent", "place": "whole"}]}`)
	if _, err := peer.Call(t.Context(), read); err == nil {
		t.Error("the editor's code answered without a block schema")
	}
	if err := peer.Install(pmdoc.ServedSchema().JSON()); err != nil {
		t.Fatal(err)
	}
	if answer, err := peer.Call(t.Context(), read); err != nil || !strings.Contains(answer, `"kind":"answered"`) {
		t.Errorf("the editor's code reads a text as %s, %v", answer, err)
	}
	ended, end := context.WithCancel(t.Context())
	end()
	if _, err := peer.Call(ended, []byte(`{"texts": {"from": 1, "count": 1}}`)); !errors.Is(err, context.Canceled) {
		t.Errorf("a call whose context ended answers %v, want context.Canceled", err)
	}
}

func peerTexts(t *testing.T, peer *doctexttest.Peer, request string) []string {
	t.Helper()
	answer, err := peer.Call(t.Context(), []byte(request))
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	if err := json.Unmarshal([]byte(answer), &texts); err != nil {
		t.Fatal(err)
	}
	for index, text := range texts {
		if text == "" {
			t.Errorf("text %d of %s is empty", index, request)
		}
	}
	return texts
}
