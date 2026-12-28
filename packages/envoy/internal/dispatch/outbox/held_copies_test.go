package outbox

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestAHandedOverHeldCopyLeavesTheRecordWithoutAScrape(t *testing.T) {
	t.Parallel()
	moment := clocktest.New(fixtureTime)
	held := newHeldCopies(moment)
	issue := "A-1"
	event := model.Event{IssueKey: &issue}
	stale := fallbackCopy{commentID: "stale", destination: "notifications.agent.s1"}
	held.hold(stale, event, model.MentionCopyHolder{EventID: 1})
	long := moment.Now().Add(-2 * fallbackClaim)
	held.mu.Lock()
	held.rows[heldCopyKey{comment: stale.commentID, destination: stale.destination}].seen = long
	held.swept = long
	held.mu.Unlock()
	entries := func() []string {
		held.mu.Lock()
		defer held.mu.Unlock()
		var comments []string
		for key := range held.rows {
			comments = append(comments, key.comment)
		}
		return comments
	}

	if count, _ := held.samples(moment.Now()); count != 0 {
		t.Fatalf("the gauges read %d, want nothing of a copy no pass found waiting for %s", count, fallbackClaim)
	}
	if got := entries(); len(got) != 1 {
		t.Fatalf("reading the gauges left the record %v, want it unchanged: the gauges only read", got)
	}
	held.hold(fallbackCopy{commentID: "fresh", destination: "notifications.agent.s1"}, event,
		model.MentionCopyHolder{EventID: 2})
	got := entries()
	t.Logf("the record after the next pass held a copy: %v", got)
	if len(got) != 1 || got[0] != "fresh" {
		t.Fatalf("the record holds %v, want the fresh copy alone: the pass drops the stale one", got)
	}
}
