package session

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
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
	if _, created, err := r.ReserveRegistration(t.Context(), sessionID, entry, admitAll, nil); err != nil || created == 0 {
		t.Fatalf("bind %s to token %s answered revision %d and %v, want a created record", sessionID, edge.Token(), created, err)
	}
	entry.Delivery = DeliveryConsumer
	if _, _, err := r.PutWithin(t.Context(), sessionID, entry, nil); err != nil {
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
	_, created, err := r.ReserveRegistration(ctx, sessionID, entry, admitAll, nil)
	if err != nil || created == 0 {
		t.Fatalf("bind %s answered revision %d and %v, want a created record", sessionID, created, err)
	}
	later := NewEdgeBinding("tok-recheck", "ada", 2_000)
	if err := r.RecheckEdgeWithin(ctx, sessionID, later, []string{"PSEEN"}, nil); err != nil {
		t.Fatalf("recheck the placeholder of %s: %v, want no error", sessionID, err)
	}
	stored, revision := newestRecord(t, client, sessionID)
	if revision != created || stored.Edge.CheckedAt() != 1_000 || !slices.Equal(stored.Projects, []string{"PSEEN", "PTAKEN"}) {
		t.Fatalf("after a recheck of its placeholder, %s's record stands at revision %d with projects %v asked at %d, want revision %d, its first registration's projects and answer",
			sessionID, revision, stored.Projects, stored.Edge.CheckedAt(), created)
	}

	entry.Delivery = DeliveryConsumer
	foreign := entry
	foreign.Edge = NewEdgeBinding("tok-other", "ada", 2_000)
	if revision, updatedAt, err := r.PutWithin(ctx, sessionID, foreign, nil); !errors.Is(err, ErrEdgeNotBound) || revision != 0 || updatedAt != 0 {
		t.Fatalf("register %s with another token: revision %d, time %d, error %v; want ErrEdgeNotBound and zero stamps", sessionID, revision, updatedAt, err)
	}
	if _, revision := newestRecord(t, client, sessionID); revision != created {
		t.Fatalf("the refused registration moved %s's revision from %d to %d", sessionID, created, revision)
	}
	settled, updatedAt, err := r.PutWithin(ctx, sessionID, entry, nil)
	if err != nil {
		t.Fatalf("settle %s's record: %v", sessionID, err)
	}
	if got, revision := newestRecord(t, client, sessionID); settled <= created || revision != settled || got.UpdatedAt != updatedAt {
		t.Fatalf("the registration answered revision %d and time %d; bucket holds revision %d and time %d, want the same stamps after revision %d",
			settled, updatedAt, revision, got.UpdatedAt, created)
	}
	if err := r.RecheckEdgeWithin(ctx, sessionID, later, []string{"PSEEN"}, nil); err != nil {
		t.Fatalf("recheck the settled record of %s: %v", sessionID, err)
	}
	if stored, _ := newestRecord(t, client, sessionID); stored.Edge.CheckedAt() != 2_000 || !slices.Equal(stored.Projects, []string{"PSEEN"}) {
		t.Fatalf("after a recheck of its settled record, %s's record holds projects %v asked at %d, want [PSEEN] asked at 2000", sessionID, stored.Projects, stored.Edge.CheckedAt())
	}
}

func TestAnUnboundWriterCannotReplaceAnEdgeBinding(t *testing.T) {
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	ctx := t.Context()
	const sessionID = "ses_no_binding_replacement"
	settleBound(t, r, sessionID, NewEdgeBinding("tok-owner", "ada", 1_000), "PSEEN")
	_, before := newestRecord(t, client, sessionID)
	unbound := SessionEntry{MachineID: "example-in-house", Delivery: DeliveryConsumer}
	if revision, updatedAt, err := r.PutWithin(ctx, sessionID, unbound, nil); !errors.Is(err, ErrEdgeNotBound) || revision != 0 || updatedAt != 0 {
		t.Errorf("register without the bound token: revision %d, time %d, error %v; want ErrEdgeNotBound and zero stamps", revision, updatedAt, err)
	}
	if _, own, registration, err := r.PutClaimRefresh(ctx, sessionID, unbound.MachineID, true, nil, nil); !errors.Is(err, ErrEdgeNotBound) || own || registration != (ClaimRegistration{}) {
		t.Errorf("refresh a claim without the bound token: own %t, registration %+v, error %v; want ErrEdgeNotBound and no registration", own, registration, err)
	}
	if got, after := newestRecord(t, client, sessionID); after != before || !got.BoundTo("tok-owner") {
		t.Errorf("the refused writes left token %q at revision %d, want tok-owner at revision %d", got.Edge.Token(), after, before)
	}
}

func TestAnEdgeWriteConfirmsAMissingDirectReadWithTheLeader(t *testing.T) {
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	const sessionID = "ses_edge_direct_miss"
	binding := NewEdgeBinding("tok-owner", "person", 1_000)
	entry := SessionEntry{
		SessionID: sessionID, MachineID: "edge-first", UpdatedAt: time.Now().UnixMilli(),
		Delivery: DeliveryConsumer, Projects: []string{"PROJ"}, Edge: binding,
	}
	value, err := encodeSessionEntry(entry)
	if err != nil {
		t.Fatal(err)
	}
	useKV(t, r, &directMissWithLeaderWrite{KeyValue: r.watcher.KV().Legacy(), key: sessionID, value: value})
	entry.MachineID = "edge-second"
	revision, _, err := r.PutWithin(t.Context(), sessionID, entry, nil)
	if err != nil || revision == 0 {
		t.Fatalf("register the matching token after a direct miss: revision %d, error %v", revision, err)
	}
	got, stored := newestRecord(t, client, sessionID)
	if stored != revision || got.MachineID != "edge-second" || !got.BoundTo(binding.Token()) {
		t.Fatalf("leader record has revision %d, machine %q, binding %v; want the matching token's write", stored, got.MachineID, got.Edge)
	}
}

type directMissWithLeaderWrite struct {
	nats.KeyValue
	key   string
	value []byte
}

func (kv *directMissWithLeaderWrite) Get(key string) (nats.KeyValueEntry, error) {
	if key != kv.key {
		return kv.KeyValue.Get(key)
	}
	if _, err := kv.KeyValue.Put(key, kv.value); err != nil {
		return nil, err
	}
	return nil, nats.ErrKeyNotFound
}

func TestFirstSharedAndEdgeRegistrationsFenceOnTheSameRevision(t *testing.T) {
	client := setupNATS(t)
	shared := openBindingRegistry(t, client)
	edge := openBindingRegistry(t, client)
	ctx := t.Context()
	entry := SessionEntry{MachineID: "edge", Projects: []string{"PROJ"}, Edge: NewEdgeBinding("tok-edge", "owner", 1_000)}

	t.Run("shared lands after the edge read", func(t *testing.T) {
		const id = "ses_shared_wins"
		var reserved uint64
		_, revision, err := edge.ReserveRegistration(ctx, id, entry, func() error {
			var err error
			_, reserved, err = shared.ReserveRegistration(ctx, id, SessionEntry{MachineID: "shared", AdmissionToken: "shared-admission"}, nil, nil)
			return err
		}, nil)
		if reserved == 0 || revision != 0 || !errors.Is(err, ErrRegistrationPending) {
			t.Fatalf("shared revision %d, edge revision %d and error %v; want only the shared reservation", reserved, revision, err)
		}
		if got, actual := newestRecord(t, client, id); actual != reserved || !got.RegistrationPending || got.Edge != nil {
			t.Fatalf("record %+v at revision %d, want shared reservation at %d", got, actual, reserved)
		}
	})

	t.Run("edge lands after the shared read", func(t *testing.T) {
		const id = "ses_edge_wins"
		var bound uint64
		var bindErr error
		seam := &raceOnFirstUpdate{KeyValue: shared.watcher.KV().Legacy(), before: func() {
			_, bound, bindErr = edge.ReserveRegistration(ctx, id, entry, admitAll, nil)
		}}
		useKV(t, shared, seam)
		_, revision, err := shared.ReserveRegistration(ctx, id, SessionEntry{MachineID: "shared", AdmissionToken: "another-admission"}, nil, nil)
		if bindErr != nil || bound == 0 || revision != 0 || !errors.Is(err, ErrEdgeNotBound) {
			t.Fatalf("edge revision %d (%v), shared revision %d (%v); want only the edge binding", bound, bindErr, revision, err)
		}
		if got, actual := newestRecord(t, client, id); actual != bound || !got.BoundTo(entry.Edge.Token()) {
			t.Fatalf("record %+v at revision %d, want the edge binding at %d", got, actual, bound)
		}
	})
}

func TestOnlyTheReservingRegistrationCanSettleASharedPlaceholder(t *testing.T) {
	client := setupNATS(t)
	shared := openBindingRegistry(t, client)
	other := openBindingRegistry(t, client)
	ctx := t.Context()
	const id, token = "ses_pending_shared", "shared-admission"
	_, reserved, err := shared.ReserveRegistration(ctx, id, SessionEntry{MachineID: "shared", AdmissionToken: token}, nil, nil)
	if err != nil || reserved == 0 {
		t.Fatalf("reserve %s: revision %d, error %v; want a reservation", id, reserved, err)
	}
	if _, err := other.RefreshFromLeader(ctx, id); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Errorf("refreshed a pending registration: %v; want no session", err)
	}
	if _, err := other.Get(id); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Errorf("cached a pending registration as a session: %v", err)
	}
	if _, state := other.Lookup(id); state != Gone {
		t.Errorf("pending registration state = %v, want Gone", state)
	}
	list, err := other.List(IncludeUnresponsive())
	selected, selectionErr := other.ListByIDs([]string{id})
	if err != nil || len(list) != 0 || selectionErr != nil || len(selected) != 0 || other.LiveCount() != 0 {
		t.Errorf("pending registration appears in normal listings: all %v (%v), selection %v (%v)", list, err, selected, selectionErr)
	}
	if got, found, err := other.StoredByWriter(ctx, id); err != nil || !found || !got.RegistrationPending || got.AdmissionToken != token {
		t.Fatalf("authority read %+v, found %t, error %v; want the stored reservation", got, found, err)
	}
	if _, revision, err := other.ReserveRegistration(ctx, id, SessionEntry{MachineID: "other", AdmissionToken: "another-admission"}, nil, nil); revision != 0 || !errors.Is(err, ErrRegistrationPending) {
		t.Errorf("reserve a pending shared registration: revision %d, error %v; want ErrRegistrationPending", revision, err)
	}

	entry := SessionEntry{MachineID: "shared", Delivery: DeliveryConsumer, AdmissionToken: "another-admission"}
	if _, _, err := other.PutWithin(ctx, id, entry, nil); !errors.Is(err, ErrRegistrationPending) {
		t.Errorf("settling another registration's reservation: %v", err)
	}
	if _, _, _, err := other.PutClaimRefresh(ctx, id, "shared", true, nil, nil); !errors.Is(err, ErrRegistrationPending) {
		t.Errorf("refreshing a claim over the reservation: %v", err)
	}
	if err := other.Delete(ctx, id); !errors.Is(err, ErrRegistrationPending) {
		t.Errorf("deleting the reservation: %v", err)
	}
	if got, err := other.DeleteIf(ctx, id, DeleteConditions{}); got != EntryUnanswered || !errors.Is(err, ErrRegistrationPending) {
		t.Errorf("conditionally deleting the reservation: %s, %v", got, err)
	}
	if got, err := other.StopWithin(ctx, id, DeleteConditions{}, func(context.Context, Stopping) error {
		t.Error("a pending reservation must not supply a scope to copy")
		return nil
	}); got != EntryUnanswered || !errors.Is(err, ErrRegistrationPending) {
		t.Errorf("stopping the reservation: %s, %v", got, err)
	}
	if err := other.RenewWithin(ctx, id, func(SessionEntry) bool { return true }, nil); err != nil {
		t.Errorf("ignoring the reservation during an outage renewal: %v", err)
	}
	if _, outcome, err := other.RewriteUnchanged(ctx, id, nil); err != nil || outcome != RewriteEntryGone {
		t.Errorf("repair rewrote the reservation: %v (%v)", outcome, err)
	}
	if _, actual := newestRecord(t, client, id); actual != reserved {
		t.Fatalf("a refused mutation moved the placeholder from %d to %d", reserved, actual)
	}

	entry.AdmissionToken = token
	settled, _, err := shared.PutWithin(ctx, id, entry, nil)
	if err != nil || settled <= reserved {
		t.Fatalf("settle %s: revision %d, error %v; want a write after %d", id, settled, err, reserved)
	}
	if err := shared.ReleaseEdgeBinding(ctx, id, reserved, nil); err != nil {
		t.Fatal(err)
	}
	if _, revision, err := other.ReserveRegistration(ctx, id, SessionEntry{MachineID: "shared", AdmissionToken: "heartbeat"}, nil, nil); revision != 0 || err != nil {
		t.Errorf("reserve a settled session: revision %d, error %v; want no write", revision, err)
	}
	if got, actual := newestRecord(t, client, id); actual != settled || got.RegistrationPending || got.AdmissionToken != token || got.Delivery != DeliveryConsumer {
		t.Errorf("record %+v at revision %d, want the settled registration at %d", got, actual, settled)
	}
}

func TestAnAbandonedSharedReservationCanBeReclaimed(t *testing.T) {
	client := setupNATS(t)
	now := &clock{}
	r := openBindingRegistry(t, client, WithSessionClock(now.Now))
	ctx := t.Context()
	const id = "ses_abandoned_shared"
	_, original, err := r.ReserveRegistration(ctx, id, SessionEntry{MachineID: "shared", AdmissionToken: "first-admission"}, nil, nil)
	if err != nil || original == 0 {
		t.Fatalf("first reservation: %d, %v", original, err)
	}
	now.advance(30 * time.Second)
	_, reclaimed, err := r.ReserveRegistration(ctx, id, SessionEntry{MachineID: "shared", AdmissionToken: "second-admission"}, nil, nil)
	if err != nil || reclaimed <= original {
		t.Fatalf("reclaim abandoned reservation: %d, %v; want a revision past %d", reclaimed, err, original)
	}
	if err := r.ReleaseEdgeBinding(ctx, id, original, nil); err != nil {
		t.Fatal(err)
	}
	if got, actual := newestRecord(t, client, id); actual != reclaimed || got.AdmissionToken != "second-admission" {
		t.Fatalf("old cleanup left %+v at revision %d, want the second reservation at %d", got, actual, reclaimed)
	}
	now.advance(30 * time.Second)
	edge := SessionEntry{MachineID: "edge", Edge: NewEdgeBinding("tok-edge", "owner", 1_000)}
	got, revision, err := r.ReserveRegistration(ctx, id, edge, admitAll, nil)
	if err != nil || revision <= reclaimed || !got.BoundTo(edge.Edge.Token()) || got.RegistrationPending {
		t.Fatalf("edge reclaim: %+v at revision %d (%v), want an edge placeholder replacing revision %d", got, revision, err, reclaimed)
	}
}

func TestTheReaperDoesNotTreatRegistrationPlaceholdersAsHeartbeats(t *testing.T) {
	client := setupNATS(t)
	now := &clock{}
	r := openBindingRegistry(t, client, WithSessionClock(now.Now),
		WithSessionLiveWindow(time.Second), WithSessionGoneHorizon(2*time.Second))
	ctx := t.Context()
	const shared, edge, settled = "ses_pending_shared", "ses_pending_edge", "ses_settled"
	_, sharedRevision, err := r.ReserveRegistration(ctx, shared, SessionEntry{MachineID: "shared", AdmissionToken: "first-admission"}, nil, nil)
	if err != nil || sharedRevision == 0 {
		t.Fatalf("reserve shared registration: %d, %v", sharedRevision, err)
	}
	_, edgeRevision, err := r.ReserveRegistration(ctx, edge, SessionEntry{
		MachineID: "edge", Edge: NewEdgeBinding("tok-edge", "owner", 1_000),
	}, admitAll, nil)
	if err != nil || edgeRevision == 0 {
		t.Fatalf("reserve edge registration: %d, %v", edgeRevision, err)
	}
	if err := r.Put(settled, SessionEntry{MachineID: "shared"}); err != nil {
		t.Fatal(err)
	}
	now.advance(3 * time.Second)
	recorded := make(map[string]Registration)
	r.CopyRegistrations(recorded)
	if _, ok := recorded[settled]; len(recorded) != 1 || !ok {
		t.Errorf("census copy = %v, want only the settled session", recorded)
	}
	if _, ok := r.CachedRegistration(settled); !ok {
		t.Error("census did not find the settled session")
	}
	for _, id := range []string{shared, edge} {
		if _, ok := r.CachedRegistration(id); ok {
			t.Errorf("census treated placeholder %s as a registration", id)
		}
	}
	if got := r.goneCandidates(now.Now()); len(got) != 1 || got[0].sessionID != settled {
		t.Errorf("gone candidates = %+v, want only the settled session", got)
	}
	kv := r.watcher.KV()
	if revision, lastSeen, err := r.judgeGone(ctx, kv, settled); err != nil || revision == 0 || lastSeen == 0 {
		t.Errorf("leader's settled record: revision %d, last seen %d, error %v; want a gone heartbeat", revision, lastSeen, err)
	}
	for _, placeholder := range []struct {
		id       string
		revision uint64
	}{{shared, sharedRevision}, {edge, edgeRevision}} {
		if revision, lastSeen, err := r.judgeGone(ctx, kv, placeholder.id); err != nil || revision != 0 || lastSeen != 0 {
			t.Errorf("judge %s: revision %d, last seen %d, error %v; want no heartbeat", placeholder.id, revision, lastSeen, err)
		}
		if err := r.ReleaseEdgeBinding(ctx, placeholder.id, placeholder.revision, nil); err != nil {
			t.Fatal(err)
		}
		if got := r.LastSeen(placeholder.id); got != 0 {
			t.Errorf("released placeholder %s had a last heartbeat at %d", placeholder.id, got)
		}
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
	if err := r.RecheckEdgeWithin(ctx, sessionID, NewEdgeBinding(token, owner, 3_000), []string{"PSEEN"}, nil); err != nil {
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
	if _, _, err := r.PutWithin(ctx, sessionID, heartbeat, nil); err != nil {
		t.Fatalf("write the heartbeat of the earlier ask on %s: %v", sessionID, err)
	}
	requireAnswer(t, "a heartbeat's write of an answer asked before the record's", 3_000, "PSEEN")
	_, own, registration, err := r.PutClaimRefresh(ctx, sessionID, "example-shared", true, []string{"PSEEN", "PTAKEN"}, early)
	if err != nil || !own {
		t.Fatalf("write the role claim of the earlier ask on %s: own %v, %v", sessionID, own, err)
	}
	requireAnswer(t, "a role claim's write of an answer asked before the record's", 3_000, "PSEEN")
	if err := r.ClaimCredentialWithin(ctx, sessionID, registration, []string{"PSEEN", "PTAKEN"}, true); err != nil {
		t.Fatalf("try to record the claim's credential separately: %v", err)
	}
	requireAnswer(t, "a post-claim credential write without a Dispatch answer", 3_000, "PSEEN")

	if _, _, _, err := r.PutClaimRefresh(ctx, sessionID, "example-shared", true, []string{"PSEEN", "PTAKEN"}, NewEdgeBinding(token, owner, 4_000)); err != nil {
		t.Fatalf("write the role claim of a later ask on %s: %v", sessionID, err)
	}
	requireAnswer(t, "a role claim's write of an answer asked after the record's", 4_000, "PSEEN", "PTAKEN")
	heartbeat.Projects, heartbeat.Edge = []string{"PSEEN"}, NewEdgeBinding(token, owner, 5_000)
	if _, _, err := r.PutWithin(ctx, sessionID, heartbeat, nil); err != nil {
		t.Fatalf("write the heartbeat of a later ask on %s: %v", sessionID, err)
	}
	requireAnswer(t, "a heartbeat's write of an answer asked after the record's", 5_000, "PSEEN")
}

// A placeholder whose first registration left it standing, with neither its own write nor its
// release (a listener that stopped in between), would hold its id's binding and refuse the
// token's every later registration. While it is young another first registration of its token
// reads it and writes nothing, since its registration may still be in flight; another token's
// never takes it, however old; after the abandonment deadline, the token's next first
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
	_, created, err := r.ReserveRegistration(ctx, sessionID, first("tok-left"), admitAll, nil)
	if err != nil || created == 0 {
		t.Fatalf("bind %s answered revision %d and %v, want a created record", sessionID, created, err)
	}
	stored, again, err := r.ReserveRegistration(ctx, sessionID, first("tok-left"), refuseAdmit, nil)
	if !errors.Is(err, ErrRegistrationPending) || again != 0 || !stored.EdgePlaceholder() || !stored.BoundTo("tok-left") {
		t.Fatalf("a second first registration of %s while its placeholder is young answered %+v at revision %d and %v, want the placeholder and nothing written", sessionID, stored, again, err)
	}

	now.advance(registrationPlaceholderAbandoned)
	stored, other, err := r.ReserveRegistration(ctx, sessionID, first("tok-other"), refuseAdmit, nil)
	if !errors.Is(err, ErrEdgeNotBound) || other != 0 || !stored.BoundTo("tok-left") {
		t.Fatalf("another token's first registration of %s over an old placeholder answered %+v at revision %d and %v, want the placeholder bound to tok-left and nothing written", sessionID, stored, other, err)
	}
	principalRefused := errors.New("the recorded principal does not match")
	if _, revision, err := r.ReserveRegistration(ctx, sessionID, first("tok-left"), func() error { return principalRefused }, nil); revision != 0 || !errors.Is(err, principalRefused) {
		t.Fatalf("reclaim with a refused principal: revision %d, error %v", revision, err)
	}
	if _, revision := newestRecord(t, client, sessionID); revision != created {
		t.Fatalf("a refused reclaim changed the row from revision %d to %d", created, revision)
	}
	asked := false
	before := now.Now().UnixMilli()
	stored, retaken, err := r.ReserveRegistration(ctx, sessionID, first("tok-left"), func() error { asked = true; return nil }, nil)
	if err != nil || retaken <= created || !asked || !stored.BoundTo("tok-left") || stored.UpdatedAt < before {
		t.Fatalf("the token's first registration of %s over its placeholder of %s ago answered %+v at revision %d (checks asked %v) and %v, want a new placeholder past revision %d",
			sessionID, registrationPlaceholderAbandoned, stored, retaken, asked, err, created)
	}
	if err := r.ReleaseEdgeBinding(ctx, sessionID, created, nil); err != nil {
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
	if _, _, err := r.PutWithin(ctx, inHouse, SessionEntry{MachineID: "example-shared", Delivery: DeliveryConsumer, Projects: []string{}}, nil); err != nil {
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
