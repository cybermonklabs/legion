//go:build testhooks

package outbox

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestTheEnvelopeOfAnUnsubscribeRequestIsTheRemovals(t *testing.T) {
	t.Parallel()
	itself := model.Actor{Kind: "session", ID: "planner"}
	for _, tc := range []struct {
		name  string
		event model.Event
		want  string
	}{
		{"a request", unsubscribeEvent(model.SubscriptionRemoveRequested, itself), "subscription.removed"},
		{"an older build's half-done request", halfDoneUnsubscribe(itself), "subscription.remove_requested"},
	} {
		event := tc.event
		event.ID, event.IssueKey, event.Project = 7, new("T-1"), "TT"
		item, subjects, err := Envelope(event, "")
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		want := []string{contracts.LegacyDispatchIssueSubject("T-1", tc.want), contracts.DispatchIssueSubject("TT", "T-1", tc.want)}
		if item.Topic != want[0] || !slices.Equal(subjects, want) {
			t.Errorf("%s: topic %q on %q, want %q", tc.name, item.Topic, subjects, want)
		}
		var sent model.Event
		if err := json.Unmarshal([]byte(item.Payload), &sent); err != nil || sent.Type != tc.want {
			t.Errorf("%s: the message is of type %q (%v), want %q", tc.name, sent.Type, err, tc.want)
		}
	}
}
