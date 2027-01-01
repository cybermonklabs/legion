package deliveryaudit_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

// TestADeliveryOnDispatchsFormIsTheClaimantsOwnRow holds a comment's delivery to its issue's
// claimant, recorded on Dispatch's form of the session's copy, to the one row the comment owes that
// claimant, and not to a second target beside it.
func TestADeliveryOnDispatchsFormIsTheClaimantsOwnRow(t *testing.T) {
	r := newRig(t)
	from := time.Now().Add(-time.Minute)
	r.call(t, http.MethodPost, "/api/v1/projects", "alice", "", map[string]any{"key": "ACME", "name": "Acme"}, http.StatusCreated)
	issue, _ := createIssue(t, r, "ACME", "Claimed", "A claimed issue.\n")
	claim(t, r, issue, "s-claimant")
	comment := r.comment(t, "/api/v1/issues/"+issue+"/comments", "alice", "", map[string]any{"body": "Over to you."})
	r.publishAll(t)
	recorded, err := r.database.Pool.Exec(context.Background(), `
		update event_delivery_state set published_destinations = array_replace(published_destinations, $2, 'notifications.dispatch.agent.ACME.s-claimant')
		where id in (select id from events where type = 'comment.created' and payload ->> 'id' = $1) and $2 = any(published_destinations)
	`, comment, contracts.LegacyAgentSubject("s-claimant"))
	if err != nil || recorded.RowsAffected() != 1 {
		t.Fatalf("record the delivery to the claimant on Dispatch's form: %d event(s), %v", recorded.RowsAffected(), err)
	}
	rows := r.audit(t, from, time.Now().Add(time.Minute))
	if found := rowsFor(rows, comment); len(found) != 1 {
		t.Errorf("the comment has the rows %v, want the claimant's alone", found)
	}
	expect(t, targetRow(t, rows, comment, agent("s-claimant")), map[string]string{"owed_reasons": "claimant", "addressed": "true"})
}
