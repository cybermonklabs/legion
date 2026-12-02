//go:build testhooks

package session

import (
	"context"
	"testing"
	"time"
)

// V2: over a writer's record that names ANOTHER session - one readForClear's seam returns as a
// writer's record whose session_id is not this key - PutClearingGap keeps none of its gap mark or
// delivery set, and answers no record: the keep is only for the session's own record. Control: the
// key test loosened from `found && stored.SessionID == sessionID` to `found` keeps the foreign
// record's fields.
func TestPutClearingGapKeepsNothingFromAWritersRecordNamingAnotherSession(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	const sessionID = "ses_clear_foreign"
	if _, err := r.PutWithin(ctx, sessionID, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	foreign := SessionEntry{SessionID: "ses_someone_else", MachineID: "edge-a", Projects: []string{"PRIV"},
		Delivery: DeliveryConsumer, Epoch: "e9", ConsumerStart: 99, ClientInstanceID: "foreign", Capabilities: []string{"forged"}, RepositoryGap: "foreign-mark"}
	restore := r.SetStoredByWriterSeamForTest(sessionID, foreign, true, nil)
	prior, own, _, err := r.PutClearingGap(ctx, sessionID, "edge-a", true, []string{"PRIV"})
	restore()
	if err != nil {
		t.Fatalf("PutClearingGap(%s): %v", sessionID, err)
	}
	after, found, err := r.StoredByWriter(ctx, sessionID)
	if err != nil || !found {
		t.Fatalf("read %s after the refresh: found=%t err=%v", sessionID, found, err)
	}
	if after.RepositoryGap != "" || after.Delivery != "" || after.Epoch != "" || after.ConsumerStart != 0 || after.ClientInstanceID != "" || len(after.Capabilities) != 0 {
		t.Errorf("PutClearingGap kept a foreign record's fields: %+v", after)
	}
	requireNoOwnRecord(t, prior, own, "over a record naming another session")
}
