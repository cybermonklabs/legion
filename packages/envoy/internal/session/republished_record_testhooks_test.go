//go:build testhooks

package session

import (
	"context"
	"encoding/json"
	"strconv"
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
	if _, _, err := r.PutWithin(ctx, sessionID, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}}, nil); err != nil {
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

// PutClearingGap answers the zero entry and false over no record at all, and over a writer's record
// that names no key, one an earlier build wrote, which it keeps but for its projects and the keys
// this build does not know: neither is the session's own registration naming its key, so neither
// names the client instance cmd/listener's roleSetHandler falls back to, and the no-key record's
// unknown key forged_key is not written back. Control: own read as `found` answers the no-key
// record and true; the no-key case copying the record whole, its unknown keys with it, stores
// forged_key.
func TestPutClearingGapAnswersNoRecordOverNoneAndOverOneNamingNoKey(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	const none, noKey = "ses_clear_none", "ses_clear_no_key"
	prior, own, _, err := r.PutClearingGap(ctx, none, "edge-a", true, []string{"PRIV"})
	if err != nil {
		t.Fatalf("PutClearingGap(%s): %v", none, err)
	}
	requireNoOwnRecord(t, prior, own, "over no record at all")

	if _, _, err := r.PutWithin(ctx, noKey, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}}, nil); err != nil {
		t.Fatalf("register %s: %v", noKey, err)
	}
	restore := r.SetStoredByWriterSeamForTest(noKey, SessionEntry{MachineID: "edge-a", Projects: []string{"PUB"}, ClientInstanceID: "instance-no-key",
		unknown: map[string]json.RawMessage{"forged_key": json.RawMessage(`"forged"`)}}, true, nil)
	prior, own, _, err = r.PutClearingGap(ctx, noKey, "edge-a", true, []string{"PRIV"})
	restore()
	if err != nil {
		t.Fatalf("PutClearingGap(%s): %v", noKey, err)
	}
	requireNoOwnRecord(t, prior, own, "over a writer's record naming no key")
	var written map[string]json.RawMessage
	value := storedValue(t, client.Conn, noKey)
	if err := json.Unmarshal(value, &written); err != nil {
		t.Fatalf("decode %s's stored record %s: %v", noKey, value, err)
	}
	if string(written["session_id"]) != strconv.Quote(noKey) || string(written["client_instance_id"]) != `"instance-no-key"` {
		t.Fatalf("the refresh of %s stored %s, want its own key and the no-key record's client instance", noKey, value)
	}
	if forged, kept := written["forged_key"]; kept {
		t.Errorf("the refresh of %s over a writer's record naming no key stored that record's unknown key forged_key = %s, want none", noKey, forged)
	}
}
