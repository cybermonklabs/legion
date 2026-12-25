package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The reviewer's lagging-cache skip at #12513's c9e37145, with a real lag: the store's watcher
// receives the leader's newer revision of the record but its apply is held (holdingCache), so the
// copy still holds the earlier revision. Inside the refresh age, a registration of the record's own
// registration adding T is admitted at the newer revision, then the interest change for the
// unsubscribe of T (the row back to the record's topics) runs on the lagging store, then the held
// registration's write. T must not land: the interest change must write, so the registration meets a
// new revision. Control: the same with the copy current, where the refresh skip writes nothing and
// the held registration lands T (the main-shared same-registration case).
func TestTesterAttackALaggingCopyDoesNotSkipTheInterestWriteBeforeAHeldRegistration(t *testing.T) {
	t.Parallel()
	const kept, other, topicT = "notifications.team.tester-lag-kept", "notifications.team.tester-lag-other", "notifications.team.tester-lag-t"
	const principal, title = "person:ada@example.com", "tester lag title"
	for _, lagging := range []bool{true, false} {
		name := "the_copy_lags_one_revision"
		if !lagging {
			name = "control_the_copy_current"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clock := time.Now()
			known, cache := observedKnown(t, func() time.Time { return clock })
			ctx := testwait.Context(t)
			const sessionID = "ses_tester_lagging_copy"
			put := func(topics []string) uint64 {
				t.Helper()
				value, err := json.Marshal(KnownSession{SessionID: sessionID, Title: title, Capabilities: []string{"aside"}, Topics: topics,
					LastSeen: clock.Add(-time.Minute).UnixMilli(), Principal: principal, PrincipalRecorded: true, Scope: NewKnownScope(principal, []string{"PUB"})})
				if err != nil {
					t.Fatal(err)
				}
				revision, err := known.watch().KV().Put(sessionID, value)
				if err != nil {
					t.Fatalf("write the record: %v", err)
				}
				return revision
			}
			put([]string{kept, other})
			testwait.Eventually(t, "the copy of the earlier revision", func() bool {
				held, found := known.Get(sessionID)
				return found && slices.Equal(held.Topics, []string{kept, other})
			})
			var held *gate
			if lagging {
				held = cache.holdApply(t, sessionID)
			}
			newer := put([]string{kept})
			if lagging {
				waitClosed(t, held.reached, "the watcher to reach the held apply of the newer revision")
				if held, _ := known.Get(sessionID); !slices.Equal(held.Topics, []string{kept, other}) {
					t.Fatalf("setup: the lagging copy holds topics %v; want the earlier revision's", held.Topics)
				}
			} else {
				testwait.Eventually(t, "the copy of the newer revision", func() bool {
					held, found := known.Get(sessionID)
					return found && slices.Equal(held.Topics, []string{kept})
				})
			}
			admission, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
			if err != nil {
				t.Fatalf("admit the registration: %v", err)
			}
			entry := SessionEntry{Title: title, Capabilities: []string{"aside"}, Projects: []string{"PUB"}, BrokerToken: true, UpdatedAt: clock.UnixMilli(), CredentialAt: clock.UnixMilli()}
			done := make(chan error, 1)
			go func() {
				done <- known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Topics: []string{kept}}, entry, false, nil)
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("the interest change: %v", err)
				}
			case <-time.After(5 * time.Second):
				if held == nil {
					t.Fatalf("the interest change had not answered 5 s in")
				}
				t.Logf("%s: the interest change had not answered 5 s in while the copy's apply is held; opening the apply", name)
				held.open()
				if err := <-done; err != nil {
					t.Fatalf("the interest change: %v", err)
				}
			}
			head, err := known.watch().KV().Get(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("OBSERVE %s: after the interest change the leader's revision is %d (the newer revision was %d)", name, head.Revision(), newer)
			if held != nil {
				held.open()
			}
			registered := KnownSession{SessionID: sessionID, Title: title, Capabilities: []string{"aside"}, Topics: []string{kept, topicT}, Principal: principal, Scope: NewKnownScope(principal, []string{"PUB"})}
			regErr := known.RecordRegistrationWithin(ctx, admission, registered, nil)
			stored := storedRecord(t, known, sessionID)
			t.Logf("OBSERVE %s: the held registration's write answered %v; the stored record's topics %v", name, regErr, stored.Topics)
			switch {
			case lagging && (slices.Contains(stored.Topics, topicT) || !errors.Is(regErr, ErrRecordWrittenSince)):
				t.Errorf("with the copy one revision behind the leader, the held registration's write answered %v and the record follows %v; want %v and no %s, which the session unsubscribed", regErr, stored.Topics, ErrRecordWrittenSince, topicT)
			case !lagging && (head.Revision() != newer || !slices.Contains(stored.Topics, topicT)):
				t.Errorf("control: with the copy current the interest change left revision %d (want %d, a skipped write) and the held registration's write left topics %v; want %s landed", head.Revision(), newer, stored.Topics, topicT)
			}
		})
	}
}

// The reviewer's item 5 at #12513's c9e37145: a keyed record recorded as one principal whose chunk is
// deleted, then an interest change under a standing entry of another registration (other projects,
// title, capabilities and admission token), as a registration through a listener whose bucket was not
// open leaves. The test reports the scope, principal, title and key the rewrite stores, and what an
// admission as the head's principal and as another principal presenting another key and no proof
// gets. It asserts only that no field of the head's private registration (its PRIV project, title and
// capabilities) is left beside the entry's scope.
func TestTesterObserveADamagedHeadOfAnotherPrincipalThanTheEntrysRegistration(t *testing.T) {
	t.Parallel()
	const (
		sessionID       = "ses_tester_damaged_other"
		head, entryPrin = "person:grace@example.com", "person:ada@example.com"
		key, hash       = "the-heads-key", "the-heads-proof-hash"
		secretTitle     = "the head's PRIV title"
		secretCap       = "the-heads-priv-capability"
	)
	topics := kvchunktest.Topics("other", 400)
	for _, row := range []struct {
		name    string
		damaged bool
		head    string
	}{
		{"a_chunk_deleted", true, head},
		{"a_chunk_deleted_the_head_recording_an_empty_principal", true, ""},
		{"control_the_record_whole", false, head},
	} {
		name, damaged, head := row.name, row.damaged, row.head
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			conn := kvchunktest.SmallPayloadNATS(t)
			known := openKnownOn(t, conn, stillNow())
			if err := seedRecord(ctx, known, KnownSession{SessionID: sessionID, Title: secretTitle, Capabilities: []string{secretCap}, Topics: topics,
				Principal: head, PrincipalRecorded: true, Scope: NewKnownScope(head, []string{"PRIV"}), KeyThumbprint: key, ProofHash: hash}); err != nil {
				t.Fatalf("seed: %v", err)
			}
			if damaged {
				kv := rawKnown(t, conn)
				chunks := kvchunktest.LiveChunkKeys(t, kv)
				if len(chunks) < 2 {
					t.Fatalf("setup: chunks %v", chunks)
				}
				if err := kv.Delete(chunks[len(chunks)/2]); err != nil {
					t.Fatal(err)
				}
			}
			entry := SessionEntry{Title: "the other registration's title", Capabilities: []string{"steer"}, Projects: []string{"PUB"}, AdmissionToken: "the-other-admission", BrokerToken: true, UpdatedAt: 1, CredentialAt: 1}
			if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Topics: topics[:len(topics)-1]}, entry, true, nil); err != nil {
				t.Fatalf("the interest change: %v", err)
			}
			after, found, err := known.Read(ctx, sessionID)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			t.Logf("OBSERVE %s: found %t principal %q recorded %t scope %+v title %q capabilities %v key %q hash %q topics %d",
				name, found, after.Principal, after.PrincipalRecorded, after.Scope, after.Title, after.Capabilities, after.KeyThumbprint, after.ProofHash, len(after.Topics))
			if damaged && after.Scope != nil && slices.Equal(after.Scope.projects, entry.Projects) && (after.Title == secretTitle || slices.Contains(after.Capabilities, secretCap)) {
				t.Errorf("the rewrite under the entry's PUB scope keeps the head's PRIV registration fields: title %q capabilities %v", after.Title, after.Capabilities)
			}
			if damaged && (after.Scope != nil || after.ScopeRecorded() || !after.PrincipalRecorded || after.Principal != head || after.KeyThumbprint != key || after.ProofHash != hash) {
				t.Errorf("over the damaged head of %q the rewrite stores scope %+v (recorded %t), principal %q recorded %t, key %q hash %q; want no scope (19cb73f3, 5e1a08a4) and the head's principal, key and hash kept",
					head, after.Scope, after.ScopeRecorded(), after.Principal, after.PrincipalRecorded, after.KeyThumbprint, after.ProofHash)
			}
			for _, who := range []string{head, entryPrin} {
				if who == "" {
					continue
				}
				admission, err := known.AdmitRegistration(ctx, sessionID, who, nil, func(held Admission) error {
					stored, retained, allowed := held.RegistrationKey("another-key", "", false)
					t.Logf("OBSERVE %s: before the clear, %s presenting another key and no proof gets key %q hash %q fresh proof %t", name, who, stored, retained, allowed)
					return nil
				})
				if err != nil {
					t.Logf("OBSERVE %s: the admission as %s answered %v", name, who, err)
					continue
				}
				gotKey, gotHash, issued := admission.RegistrationKey("another-key", "", false)
				t.Logf("OBSERVE %s: after the admission, %s presenting another key and no proof gets key %q hash %q fresh proof %t", name, who, gotKey, gotHash, issued)
			}
		})
	}
}

// The PR's second "not proven" item (the reviewer's item 4 at #12513's c9e37145), in the store: a
// registration whose record holds no topics ("topics":[]), inside the refresh age, then a second
// admission of the same registration, then the interest change the session's DELETE of its row makes
// (the row gone, so no topics), then the held registration's write adding T. The run reports whether
// T lands. Rows: the row gone (nil topics) and the row emptied ([] topics). Control: a record that
// holds a topic, where the change must write, so the held registration meets a new revision.
func TestTesterObserveAnInterestChangeWithNoRowOverAnEmptyRecordBeforeAHeldRegistration(t *testing.T) {
	t.Parallel()
	const keep, topicT = "notifications.team.tester-dep2-keep", "notifications.team.tester-dep2-t"
	const principal, title = "person:ada@example.com", "tester dep2 title"
	for _, tc := range []struct {
		name        string
		first, row  []string
		assertFence bool
	}{
		{"empty_record_row_gone", []string{}, nil, false},
		{"empty_record_row_emptied", []string{}, []string{}, false},
		{"control_record_with_a_topic_row_gone", []string{keep}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := time.Now()
			known := openKnown(t, func() time.Time { return clock })
			ctx := testwait.Context(t)
			sessionID := "ses_tester_dep2_" + tc.name
			first, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
			if err != nil {
				t.Fatalf("admit the first registration: %v", err)
			}
			if err := known.RecordRegistrationWithin(ctx, first, KnownSession{SessionID: sessionID, Title: title, Capabilities: []string{"aside"}, Topics: tc.first, Principal: principal, Scope: NewKnownScope(principal, []string{"PUB"})}, nil); err != nil {
				t.Fatalf("record the first registration: %v", err)
			}
			raw, err := known.watch().KV().Get(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the copy of the first registration", func() bool {
				_, found := known.Get(sessionID)
				return found
			})
			admission, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
			if err != nil {
				t.Fatalf("admit the second registration: %v", err)
			}
			entry := SessionEntry{Title: title, Capabilities: []string{"aside"}, Projects: []string{"PUB"}, BrokerToken: true, UpdatedAt: clock.UnixMilli(), CredentialAt: clock.UnixMilli()}
			if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Topics: tc.row}, entry, true, nil); err != nil {
				t.Fatalf("the interest change: %v", err)
			}
			after, err := known.watch().KV().Get(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			regErr := known.RecordRegistrationWithin(ctx, admission, KnownSession{SessionID: sessionID, Title: title, Capabilities: []string{"aside"}, Topics: []string{topicT}, Principal: principal, Scope: NewKnownScope(principal, []string{"PUB"})}, nil)
			stored := storedRecord(t, known, sessionID)
			t.Logf("OBSERVE %s: the first record %s (revision %d); after the interest change revision %d; the held registration answered %v; T landed %t (topics %#v)",
				tc.name, raw.Value(), raw.Revision(), after.Revision(), regErr, slices.Contains(stored.Topics, topicT), stored.Topics)
			if tc.assertFence && (slices.Contains(stored.Topics, topicT) || !errors.Is(regErr, ErrRecordWrittenSince)) {
				t.Errorf("control: over a record holding a topic the change with no row left the held registration answering %v and topics %v; want %v and no %s", regErr, stored.Topics, ErrRecordWrittenSince, topicT)
			}
		})
	}
}

func testerHoldingKnownOn(t *testing.T, conn *nats.Conn, now func() time.Time) (*KnownSessions, *holdingCache) {
	t.Helper()
	known := openKnownOn(t, conn, now)
	previous := known.watch()
	previous.End(testwait.Context(t))
	held := &holdingCache{Cache: knownCache{known}}
	replacement := kvwatch.New("known session store", previous.KV(), held, append([]kvwatch.Option{kvwatch.WithLogger(known.log)}, known.watchOptions...)...)
	known.openMu.Lock()
	known.watcher = replacement
	known.openMu.Unlock()
	replacement.Start()
	if err := known.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("the replaced watcher's first read did not complete: %v", err)
	}
	return known, held
}

// The reviewer's item 3 at #12513's c9e37145, across two listeners: a newer build's record holding a
// field this build does not know, a registration through listener A that stores it chunked with that
// field, a chunk deleted, then the interest change through listener B. Where B's copy holds the
// registration's revision, B learned the field only from its watch, and the rewrite must keep it. A
// row where B's copy has not applied the registration's revision reports what the rewrite keeps (the
// change says it keeps only the fields the copy holds of the revision the leader holds).
func TestTesterAttackASecondListenersRewriteOverADamagedRecordKeepsANewerBuildField(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_tester_second_listener_field"
	const field, value = "tester_newer_build_field", `{"kept":"by the second listener"}`
	topics := kvchunktest.Topics("second", 400)
	for _, lagging := range []bool{false, true} {
		name := "second_listener_current"
		if lagging {
			name = "observe_second_listener_lagging"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now := stillNow()
			conn := kvchunktest.SmallPayloadNATS(t)
			first := openKnownOn(t, conn, now)
			second, cache := testerHoldingKnownOn(t, conn, now)
			ctx := testwait.Context(t)
			raw := fmt.Sprintf(`{"session_id":%q,"title":"written by a newer build","topics":[],"last_seen":%d,%q:%s}`, sessionID, now().UnixMilli(), field, value)
			if _, err := rawKnown(t, conn).Put(sessionID, []byte(raw)); err != nil {
				t.Fatal(err)
			}
			for _, known := range []*KnownSessions{first, second} {
				testwait.Eventually(t, "each copy to hold the newer build's record", func() bool {
					record, ok := known.Get(sessionID)
					return ok && record.Title == "written by a newer build"
				})
			}
			var held *gate
			if lagging {
				held = cache.holdApply(t, sessionID)
			}
			if err := register(t, first, KnownSession{SessionID: sessionID, Title: "registered through listener A", Topics: topics, Principal: "ada@example.com"}); err != nil {
				t.Fatalf("register through A: %v", err)
			}
			if lagging {
				waitClosed(t, held.reached, "B's watcher to reach the held apply of the registration")
			} else {
				testwait.Eventually(t, "B's copy of the registration", func() bool {
					record, ok := second.Get(sessionID)
					return ok && record.Title == "registered through listener A"
				})
			}
			readField := func() (json.RawMessage, bool) {
				t.Helper()
				handle, _ := second.watch().Handle()
				stored, err := handle.ReadFromLeader(ctx, sessionID)
				if err != nil {
					t.Fatalf("read the record from the leader: %v", err)
				}
				whole, _, _, err := kvchunk.Read(ctx, handle, sessionID, stored.Value, stored.Revision)
				if err != nil {
					t.Fatalf("read the record whole: %v", err)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(whole, &fields); err != nil {
					t.Fatal(err)
				}
				got, ok := fields[field]
				return got, ok
			}
			if got, ok := readField(); !ok || string(got) != value {
				t.Fatalf("setup: the registration through A stored %s %s (present %t); want the newer build's %s before the chunk is deleted", field, got, ok, value)
			}
			kv := rawKnown(t, conn)
			chunks := kvchunktest.LiveChunkKeys(t, kv)
			if len(chunks) < 2 {
				t.Fatalf("setup: chunks %v", chunks)
			}
			if err := kv.Delete(chunks[len(chunks)/2]); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				done <- second.RecordWithin(ctx, KnownSession{SessionID: sessionID, Topics: topics[:len(topics)-1]}, registrationNaming(), true, nil)
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("the interest change through B: %v", err)
				}
			case <-time.After(5 * time.Second):
				if held == nil {
					t.Fatalf("the interest change through B had not answered 5 s in")
				}
				held.open()
				if err := <-done; err != nil {
					t.Fatalf("the interest change through B: %v", err)
				}
			}
			if held != nil {
				held.open()
			}
			handle, _ := second.watch().Handle()
			stored, err := handle.ReadFromLeader(ctx, sessionID)
			if err != nil {
				t.Fatalf("read the record from the leader: %v", err)
			}
			whole, _, _, err := kvchunk.Read(ctx, handle, sessionID, stored.Value, stored.Revision)
			if err != nil {
				t.Fatalf("read the rewritten record whole: %v", err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(whole, &fields); err != nil {
				t.Fatal(err)
			}
			got, ok := fields[field]
			t.Logf("OBSERVE %s: the rewrite through B holds %s %s (present %t), title %s, principal %s", name, field, got, ok, fields["title"], fields["principal"])
			if !lagging && (!ok || string(got) != value) {
				t.Errorf("the rewrite through the second listener holds %s %s (present %t); want the newer build's %s, which its copy holds of the registration's revision", field, got, ok, value)
			}
		})
	}
}
