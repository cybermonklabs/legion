package session

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A session's binding to the agent token that registered it through an edge listener is the
// record's own (edge_binding.go): DecodeEntry reads its three keys into the entry's one binding,
// not into the keys this build does not know, and encodeSessionEntry writes them back as read, so
// every write that carries the entry it read carries the binding, and one that clears it leaves no
// key behind.
func TestAnEdgeBoundEntryKeepsItsBindingThroughDecodeAndEncode(t *testing.T) {
	stored := []byte(`{"session_id":"ses_bound","machine_id":"example-shared","updated_at":1700000000000,"projects":["PSEEN"],` +
		`"edge_token":"tok-bound","edge_owner":"ada","edge_checked_at":1700000001234,"later_key":"kept"}`)
	entry, err := DecodeEntry("ses_bound", stored)
	if err != nil {
		t.Fatalf("decode the bound record: %v", err)
	}
	want := EdgeBinding{token: "tok-bound", owner: "ada", checkedAt: 1700000001234}
	if got := entry.Edge; got == nil || *got != want {
		t.Fatalf("the decoded record's binding is %+v, want %+v", got, want)
	}
	if unknown := slices.Sorted(maps.Keys(entry.unknown)); !slices.Equal(unknown, []string{"later_key"}) {
		t.Fatalf("the decoded record keeps %v as keys this build does not know, want only later_key: the binding's keys are the entry's own", unknown)
	}

	encoded, err := encodeSessionEntry(entry)
	if err != nil {
		t.Fatalf("encode the bound record: %v", err)
	}
	var written map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &written); err != nil {
		t.Fatalf("read the encoded record %s: %v", encoded, err)
	}
	for key, value := range map[string]string{"edge_token": `"tok-bound"`, "edge_owner": `"ada"`, "edge_checked_at": `1700000001234`, "later_key": `"kept"`} {
		if string(written[key]) != value {
			t.Errorf("the encoded record writes %s as %s, want %s: %s", key, written[key], value, encoded)
		}
	}
	again, err := DecodeEntry("ses_bound", encoded)
	if err != nil {
		t.Fatalf("decode the record written back: %v", err)
	}
	if got := again.Edge; got == nil || *got != want {
		t.Fatalf("the record written back reads its binding as %+v, want %+v", got, want)
	}

	entry.Edge = nil
	cleared, err := encodeSessionEntry(entry)
	if err != nil {
		t.Fatalf("encode the record with its binding cleared: %v", err)
	}
	written = nil
	if err := json.Unmarshal(cleared, &written); err != nil {
		t.Fatalf("read the cleared record %s: %v", cleared, err)
	}
	for _, key := range []string{"edge_token", "edge_owner", "edge_checked_at"} {
		if _, kept := written[key]; kept {
			t.Errorf("the record written with its binding cleared still writes %s: %s", key, cleared)
		}
	}
	if string(written["later_key"]) != `"kept"` {
		t.Errorf("the record written with its binding cleared lost the key this build does not know: %s", cleared)
	}
}

// A record whose keys of a binding name a person or an answer's time beside no token is one no
// listener writes: each build that knows the keys writes all three from one binding, or none. So
// DecodeEntry refuses it as no registration of its key (ErrEntryUnbound), whether or not it names
// that key, rather than read it as an in-house session's record made of a broken binding; a
// record naming none of the three is an unbound session's, and NewEdgeBinding makes no binding of
// an empty token.
func TestARecordNamingABindingsPersonButNoTokenIsNoRegistration(t *testing.T) {
	const fields = `"machine_id":"example-shared","updated_at":1700000000000,"projects":["PSEEN"]`
	for _, row := range []struct {
		name, value string
	}{
		{"an owner and no token", `{"session_id":"ses_owner_only",` + fields + `,"edge_owner":"ada"}`},
		{"an owner beside an empty token", `{"session_id":"ses_owner_only",` + fields + `,"edge_token":"","edge_owner":"ada","edge_checked_at":1700000001234}`},
		{"an answer's time and no token", `{"session_id":"ses_owner_only",` + fields + `,"edge_checked_at":1700000001234}`},
		{"an owner and no token in a record naming no key", `{` + fields + `,"edge_owner":"ada"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			entry, err := DecodeEntry("ses_owner_only", []byte(row.value))
			if !errors.Is(err, ErrEntryUnbound) {
				t.Fatalf("DecodeEntry of %s answered %+v and %v, want an error wrapping ErrEntryUnbound", row.value, entry, err)
			}
		})
	}
	unbound, err := DecodeEntry("ses_owner_only", []byte(`{"session_id":"ses_owner_only",`+fields+`}`))
	if err != nil || unbound.Edge != nil {
		t.Fatalf("DecodeEntry of a record naming no binding answered %+v and %v, want an unbound entry", unbound, err)
	}
	if binding := NewEdgeBinding("", "ada", 1700000001234); binding != nil {
		t.Fatalf("NewEdgeBinding of an empty token made %+v, want no binding", binding)
	}
}

// newestRecord is the newest record the session bucket's stream holds for key, read from the
// stream's leader, and the revision it is stored at.
func newestRecord(t *testing.T, client *bus.Client, key string) (SessionEntry, uint64) {
	t.Helper()
	message, err := client.JS().GetLastMsg("KV_"+bus.SessionBucket, testnats.KVSubject(bus.SessionBucket, key))
	if err != nil {
		t.Fatalf("read %s's newest record: %v", key, err)
	}
	entry, err := DecodeEntry(key, message.Data)
	if err != nil {
		t.Fatalf("decode %s's newest record: %v", key, err)
	}
	return entry, message.Sequence
}

// admitAll is a first registration's checks that admit it.
func admitAll() error { return nil }

// settleBound binds sessionID to edge's token by a first registration's create, and settles the
// record as that registration's own write does, on consumer delivery, with projects.
func settleBound(t *testing.T, r *SessionRegistry, sessionID string, edge *EdgeBinding, projects ...string) {
	t.Helper()
	entry := SessionEntry{MachineID: "example-shared", Projects: projects, Edge: edge}
	if _, created, err := r.BindEdgeWithin(t.Context(), sessionID, entry, admitAll); err != nil || created == 0 {
		t.Fatalf("bind %s to token %s answered revision %d and %v, want a created record", sessionID, edge.Token(), created, err)
	}
	entry.Delivery = DeliveryConsumer
	if _, err := r.PutWithin(t.Context(), sessionID, entry); err != nil {
		t.Fatalf("settle %s's record: %v", sessionID, err)
	}
}

// A recheck writes nothing over a placeholder, the record a first registration holds its binding
// with until its own write lands (SessionEntry.EdgePlaceholder): the placeholder keeps the
// revision it was created at, which the count of the person's sessions is fenced on
// (EdgeSessionsAheadOf), so a recheck of a later answer naming other projects can never move it
// past a later first registration's record. Once the registration's own write settled the
// record, the same recheck writes the answer.
func TestARecheckWritesNothingOverAPlaceholder(t *testing.T) {
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	ctx := t.Context()
	const sessionID = "ses_recheck_placeholder"
	asked := NewEdgeBinding("tok-recheck", "ada", 1_000)
	entry := SessionEntry{MachineID: "example-shared", Projects: []string{"PSEEN", "PTAKEN"}, Edge: asked}
	_, created, err := r.BindEdgeWithin(ctx, sessionID, entry, admitAll)
	if err != nil || created == 0 {
		t.Fatalf("bind %s answered revision %d and %v, want a created record", sessionID, created, err)
	}
	later := NewEdgeBinding("tok-recheck", "ada", 2_000)
	if err := r.RecheckEdgeWithin(ctx, sessionID, later, []string{"PSEEN"}); err != nil {
		t.Fatalf("recheck the placeholder of %s: %v, want no error", sessionID, err)
	}
	stored, revision := newestRecord(t, client, sessionID)
	if revision != created || stored.Edge.CheckedAt() != 1_000 || !slices.Equal(stored.Projects, []string{"PSEEN", "PTAKEN"}) {
		t.Fatalf("after a recheck of its placeholder, %s's record stands at revision %d with projects %v asked at %d, want revision %d, its first registration's projects and answer",
			sessionID, revision, stored.Projects, stored.Edge.CheckedAt(), created)
	}

	entry.Delivery = DeliveryConsumer
	if _, err := r.PutWithin(ctx, sessionID, entry); err != nil {
		t.Fatalf("settle %s's record: %v", sessionID, err)
	}
	if err := r.RecheckEdgeWithin(ctx, sessionID, later, []string{"PSEEN"}); err != nil {
		t.Fatalf("recheck the settled record of %s: %v", sessionID, err)
	}
	if stored, _ := newestRecord(t, client, sessionID); stored.Edge.CheckedAt() != 2_000 || !slices.Equal(stored.Projects, []string{"PSEEN"}) {
		t.Fatalf("after a recheck of its settled record, %s's record holds projects %v asked at %d, want [PSEEN] asked at 2000", sessionID, stored.Projects, stored.Edge.CheckedAt())
	}
}

// A write for the bound token's own request writes its projects only from an answer asked after
// the one the record holds. The race: a heartbeat asks Dispatch while the token still lists
// PTAKEN; Dispatch then takes PTAKEN off the token, and an edge check asks and writes that later
// answer; the heartbeat's write, and a role claim made on the same early ask, land after it. Each
// keeps the record's projects and answer's time, so neither puts PTAKEN back. A write of a later
// answer than the record's is written, by each writer.
func TestAWriteOfAnEarlierAnswerPutsBackNoProjectALaterAnswerTookAway(t *testing.T) {
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	ctx := t.Context()
	const sessionID, token, owner = "ses_earlier_answer", "tok-earlier", "ada"
	settleBound(t, r, sessionID, NewEdgeBinding(token, owner, 1_000), "PSEEN", "PTAKEN")
	if err := r.RecheckEdgeWithin(ctx, sessionID, NewEdgeBinding(token, owner, 3_000), []string{"PSEEN"}); err != nil {
		t.Fatalf("write the edge check's later answer on %s: %v", sessionID, err)
	}
	requireAnswer := func(t *testing.T, after string, checkedAt int64, projects ...string) {
		t.Helper()
		stored, _ := newestRecord(t, client, sessionID)
		if !stored.BoundTo(token) || stored.Edge.CheckedAt() != checkedAt || !slices.Equal(stored.Projects, projects) {
			t.Errorf("after %s, %s's record is bound to %q with projects %v asked at %d, want token %s with %v asked at %d",
				after, sessionID, stored.Edge.Token(), stored.Projects, stored.Edge.CheckedAt(), token, projects, checkedAt)
		}
	}

	early := NewEdgeBinding(token, owner, 2_000)
	heartbeat := SessionEntry{MachineID: "example-shared", Delivery: DeliveryConsumer, Projects: []string{"PSEEN", "PTAKEN"}, Edge: early}
	if _, err := r.PutWithin(ctx, sessionID, heartbeat); err != nil {
		t.Fatalf("write the heartbeat of the earlier ask on %s: %v", sessionID, err)
	}
	requireAnswer(t, "a heartbeat's write of an answer asked before the record's", 3_000, "PSEEN")
	if _, own, _, err := r.PutClaimRefresh(ctx, sessionID, "example-shared", true, []string{"PSEEN", "PTAKEN"}, early); err != nil || !own {
		t.Fatalf("write the role claim of the earlier ask on %s: own %v, %v", sessionID, own, err)
	}
	requireAnswer(t, "a role claim's write of an answer asked before the record's", 3_000, "PSEEN")

	if _, _, _, err := r.PutClaimRefresh(ctx, sessionID, "example-shared", true, []string{"PSEEN", "PTAKEN"}, NewEdgeBinding(token, owner, 4_000)); err != nil {
		t.Fatalf("write the role claim of a later ask on %s: %v", sessionID, err)
	}
	requireAnswer(t, "a role claim's write of an answer asked after the record's", 4_000, "PSEEN", "PTAKEN")
	heartbeat.Projects, heartbeat.Edge = []string{"PSEEN"}, NewEdgeBinding(token, owner, 5_000)
	if _, err := r.PutWithin(ctx, sessionID, heartbeat); err != nil {
		t.Fatalf("write the heartbeat of a later ask on %s: %v", sessionID, err)
	}
	requireAnswer(t, "a heartbeat's write of an answer asked after the record's", 5_000, "PSEEN")
}

// A placeholder whose first registration left it standing, with neither its own write nor its
// release (a listener that stopped in between), would hold its id's binding and refuse the
// token's every later registration. While it is young another first registration of its token
// reads it and writes nothing, since its registration may still be in flight; another token's
// never takes it, however old; once it is edgePlaceholderAbandoned old, the token's next first
// registration asks its checks again and binds the id at a later revision, and the release of
// the registration that left the placeholder, fenced on the revision it created, keeps the new one.
func TestAPlaceholderItsRegistrationLeftIsBoundAgainByItsTokensNextFirstRegistration(t *testing.T) {
	client := setupNATS(t)
	now := &clock{}
	r := openBindingRegistry(t, client, WithSessionClock(now.Now))
	ctx := t.Context()
	const sessionID = "ses_abandoned_placeholder"
	first := func(token string) SessionEntry {
		return SessionEntry{MachineID: "example-shared", Projects: []string{"PSEEN"}, Edge: NewEdgeBinding(token, "ada", now.Now().UnixMilli())}
	}
	refuseAdmit := func() error {
		t.Error("a registration that found the placeholder standing asked its first registration's checks")
		return errors.New("not a first registration")
	}
	_, created, err := r.BindEdgeWithin(ctx, sessionID, first("tok-left"), admitAll)
	if err != nil || created == 0 {
		t.Fatalf("bind %s answered revision %d and %v, want a created record", sessionID, created, err)
	}
	stored, again, err := r.BindEdgeWithin(ctx, sessionID, first("tok-left"), refuseAdmit)
	if err != nil || again != 0 || !stored.EdgePlaceholder() || !stored.BoundTo("tok-left") {
		t.Fatalf("a second first registration of %s while its placeholder is young answered %+v at revision %d and %v, want the placeholder and nothing written", sessionID, stored, again, err)
	}

	now.advance(edgePlaceholderAbandoned)
	stored, other, err := r.BindEdgeWithin(ctx, sessionID, first("tok-other"), refuseAdmit)
	if err != nil || other != 0 || !stored.BoundTo("tok-left") {
		t.Fatalf("another token's first registration of %s over an old placeholder answered %+v at revision %d and %v, want the placeholder bound to tok-left and nothing written", sessionID, stored, other, err)
	}
	asked := false
	before := now.Now().UnixMilli()
	stored, retaken, err := r.BindEdgeWithin(ctx, sessionID, first("tok-left"), func() error { asked = true; return nil })
	if err != nil || retaken <= created || !asked || !stored.BoundTo("tok-left") || stored.UpdatedAt < before {
		t.Fatalf("the token's first registration of %s over its placeholder of %s ago answered %+v at revision %d (checks asked %v) and %v, want a new placeholder past revision %d",
			sessionID, edgePlaceholderAbandoned, stored, retaken, asked, err, created)
	}
	if err := r.ReleaseEdgeBinding(ctx, sessionID, created); err != nil {
		t.Fatalf("release the placeholder %s's first registration left at revision %d: %v", sessionID, created, err)
	}
	if _, revision := newestRecord(t, client, sessionID); revision != retaken {
		t.Fatalf("after the release fenced on revision %d, %s's record stands at revision %d, want the new placeholder's %d", created, sessionID, revision, retaken)
	}
}

// A delete that names an agent token (DeleteConditions.EdgeToken), an edge-forwarded request's,
// removes a record only while it is bound to that token, at the revision it read it bound: a
// record bound to another token and an in-house session's are kept, answered EntryKeptNotBound,
// so a registration of another credential that ended the binding after the request was admitted
// keeps its record.
func TestADeleteOfAnAgentTokenRemovesOnlyARecordBoundToIt(t *testing.T) {
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	ctx := t.Context()
	const bound, inHouse = "ses_delete_bound", "ses_delete_in_house"
	settleBound(t, r, bound, NewEdgeBinding("tok-delete", "ada", 1_000), "PSEEN")
	if _, err := r.PutWithin(ctx, inHouse, SessionEntry{MachineID: "example-shared", Delivery: DeliveryConsumer, Projects: []string{}}); err != nil {
		t.Fatalf("register %s in-house: %v", inHouse, err)
	}
	for _, row := range []struct{ sessionID, token string }{{bound, "tok-other"}, {inHouse, "tok-delete"}} {
		_, before := newestRecord(t, client, row.sessionID)
		outcome, err := r.DeleteIf(ctx, row.sessionID, DeleteConditions{EdgeToken: row.token})
		if err != nil || outcome != EntryKeptNotBound {
			t.Errorf("a delete of %s for token %s answered %s and %v, want %s", row.sessionID, row.token, outcome, err, EntryKeptNotBound)
		}
		if _, after := newestRecord(t, client, row.sessionID); after != before {
			t.Errorf("after a delete of %s for token %s, its record moved from revision %d to %d, want it kept", row.sessionID, row.token, before, after)
		}
	}
	if outcome, err := r.DeleteIf(ctx, bound, DeleteConditions{EdgeToken: "tok-delete"}); err != nil || outcome != EntryDeleted {
		t.Fatalf("a delete of %s for the token it is bound to answered %s and %v, want %s", bound, outcome, err, EntryDeleted)
	}
}
