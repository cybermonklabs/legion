package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk/kvchunktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestARecordCoversAMessageOnlyBehindAnUnsettledOneOfItsSet(t *testing.T) {
	t.Parallel()
	owed := func(stream string, sequence uint64, project string) ExpiryCandidate {
		return ExpiryCandidate{StreamID: stream, Sequence: sequence, AccessFacts: ExpiryAccessFacts{Projects: []string{project}}}
	}
	settled := func(through uint64) []ExpirySettled {
		return []ExpirySettled{{StreamID: "stream-a", FirstSequence: 1, Sequence: through}}
	}
	next := owed("stream-a", 7, "INFRA")
	for _, row := range []struct {
		name   string
		expiry *KnownExpiry
		want   bool
	}{
		{"nothing", nil, false},
		{"an older message of its set", &KnownExpiry{Owed: []ExpiryCandidate{owed("stream-a", 3, "INFRA")}}, true},
		{"the message itself", &KnownExpiry{Owed: []ExpiryCandidate{next}}, true},
		{"a later message of its set", &KnownExpiry{Owed: []ExpiryCandidate{owed("stream-a", 8, "INFRA")}}, false},
		{"an older message of other access facts", &KnownExpiry{Owed: []ExpiryCandidate{owed("stream-a", 3, "PRIV")}}, false},
		{"an older message of another stream", &KnownExpiry{Owed: []ExpiryCandidate{owed("stream-b", 3, "INFRA")}}, false},
		{"an older message that is settled", &KnownExpiry{Owed: []ExpiryCandidate{owed("stream-a", 3, "INFRA")}, Settled: settled(5)}, false},
		{"a position at the message", &KnownExpiry{Settled: settled(7)}, true},
		{"an older message already lost", &KnownExpiry{Lost: []ExpiryCandidate{owed("stream-a", 3, "INFRA")}}, false},
	} {
		if got := row.expiry.Covers(next); got != row.want {
			t.Errorf("a record that holds %s covers the message: %t, want %t", row.name, got, row.want)
		}
	}
}

func TestMessagesThatAskDifferentlyOfTheirReaderAreDifferentSets(t *testing.T) {
	t.Parallel()
	sets := func() []ExpiryAccessFacts {
		var facts []ExpiryAccessFacts
		for _, asks := range []*ExpiryAsks{
			nil, {}, {Unplaced: true}, {Unplaced: true, Quote: true}, {Results: []string{"PRIV"}}, {Results: []string{"PRIV"}, ResultsUnread: "unread"}, {Undelivered: []string{"PRIV"}},
		} {
			facts = append(facts, ExpiryAccessFacts{Projects: []string{"INFRA"}, Asks: asks})
		}
		for _, login := range []native.LoginEntry{"login:", "login:INFRA", "login:INFRA,PRIV"} {
			facts = append(facts, ExpiryAccessFacts{Projects: []string{"INFRA"}, Login: login})
		}
		return facts
	}
	for i, owed := range sets() {
		record := &KnownExpiry{Owed: []ExpiryCandidate{{StreamID: "stream-a", Sequence: 3, AccessFacts: owed}}}
		for j, next := range sets() {
			if got := record.Covers(ExpiryCandidate{StreamID: "stream-a", Sequence: 7, AccessFacts: next}); got != (i == j) {
				t.Errorf("a message with the facts %+v (asks %+v) covers one with %+v (asks %+v): %t, want %t", owed, owed.Asks, next, next.Asks, got, i == j)
			}
		}
	}
}

func storeAheadOfCopy(t *testing.T, known *KnownSessions, record KnownSession, unknown map[string]json.RawMessage) uint64 {
	t.Helper()
	ctx := testwait.Context(t)
	value, err := store.EncodeKeeping(record, unknown)
	if err != nil {
		t.Fatal(err)
	}
	watcher := known.watch()
	kv, epoch := watcher.Handle()
	written, err := known.writeRecord(ctx, watcher, kv, epoch, record.SessionID, record, value, unknown, kvchunk.Layout{},
		func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error) {
			return kv.PutWithin(ctx, record.SessionID, value)
		}, nil)
	if err != nil || !written.Stored {
		t.Fatalf("store the record of %s: %+v, %v", record.SessionID, written, err)
	}
	if observed, err := known.Observe(ctx, 5*time.Second); err != nil || !observed.CaughtUp {
		t.Fatalf("the watcher did not deliver the record of %s: %+v, %v", record.SessionID, observed, err)
	}
	record.Expiry = nil
	known.mu.Lock()
	defer known.mu.Unlock()
	known.records.Put(watcher, epoch, record.SessionID, newKnownRow(record, written.Layout), written.Revision+1000)
	known.keepUnknown(record.SessionID, nil)
	return written.Revision
}

func TestAWriteFromAnOlderCopyKeepsWhatTheExpiryWalkRecorded(t *testing.T) {
	t.Parallel()
	const principal = "person:ada@example.com"
	for _, layout := range []struct {
		name    string
		open    func(t *testing.T, now func() time.Time) *KnownSessions
		topics  []string
		chunked bool
	}{
		{"a whole record", openKnown, []string{"notifications.team.owed.>"}, false},
		{"a record in chunks", func(t *testing.T, now func() time.Time) *KnownSessions {
			t.Helper()
			return openKnownOn(t, kvchunktest.SmallPayloadNATS(t), now)
		}, kvchunktest.Topics("owed", 600), true},
	} {
		t.Run(layout.name, func(t *testing.T) {
			t.Parallel()
			at := time.Now()
			known := layout.open(t, func() time.Time { return at })
			ctx := testwait.Context(t)
			lost := ExpiryCandidate{StreamID: "stream-a", Sequence: 12}
			private := ExpiryAccessFacts{Projects: []string{"PRIV"}}
			expiry := KnownExpiry{
				StreamID: "stream-a", RegisteredAfter: 7,
				Follows:   []ExpiryFollow{{Topic: layout.topics[0], AfterSequence: 41}},
				Owed:      []ExpiryCandidate{{StreamID: "stream-a", Sequence: 57, AccessFacts: private, Noted: true, Behind: []ExpiryBehind{{Sequence: 58, StoredAt: 6}}}},
				Lost:      []ExpiryCandidate{lost},
				Open:      []ExpiryOpenSet{{StreamID: "stream-a", Sequence: 44, StoredAt: 5, AccessFacts: private}},
				Settled:   []ExpirySettled{{StreamID: "stream-a", FirstSequence: 3, Sequence: 40}},
				Confirmed: []ExpiryKey{{StreamID: FrontKeyStream("stream-a"), Sequence: 2}},
				Notices:   []ExpiryKey{{StreamID: DamagedRecordStream, Sequence: 9}},
				Reports:   []ExpiryReport{{Key: lost.Key(), Losses: []ExpiryKey{lost.Key()}}},
				ToldUnder: time.Date(2026, 12, 28, 12, 0, 0, 13, time.UTC),
				Told:      true, Stopped: true, Judged: ExpiryKey{StreamID: "stream-a", Sequence: 11},
			}
			unknown := map[string]json.RawMessage{"of_a_newer_build": json.RawMessage(`{"kept":true}`)}
			registered := func(sessionID, principal string) KnownSession {
				return KnownSession{SessionID: sessionID, Title: "registered again", Capabilities: []string{"aside"}, Topics: layout.topics,
					Principal: principal, Scope: NewKnownScope(principal, TokenProjects{Named: []string{"INFRA"}})}
			}
			claim := ClaimRegistration{AdmissionToken: "admission-a", UpdatedAt: 7}
			entry := SessionEntry{AdmissionToken: claim.AdmissionToken, UpdatedAt: claim.UpdatedAt, ClaimedAt: claim.UpdatedAt, Projects: []string{"PRIV"}, BrokerToken: true}
			for _, writer := range []struct {
				name, sessionID string
				write           func(sessionID string) error
			}{
				{"a change of the followed topics", "ses_topics", func(sessionID string) error {
					return known.ReconcileTopicsWithin(ctx, sessionID, registrationNaming("INFRA"), true, func(context.Context) ([]string, bool, error) { return layout.topics, true, nil }, nil, nil)
				}},
				{"a clean stop's touch", "ses_touch", func(sessionID string) error {
					return known.TouchWithin(ctx, sessionID, registrationNaming("INFRA"), nil)
				}},
				{"a registration", "ses_registration", func(sessionID string) error {
					return register(t, known, registered(sessionID, principal))
				}},
				{"a registration sent again", "ses_again", func(sessionID string) error {
					admission, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
					if err != nil {
						return err
					}
					return known.RecordRegistrationAgainWithin(ctx, ctx, admission, registered(sessionID, principal), nil)
				}},
				{"a registration by another principal", "ses_principal", func(sessionID string) error {
					return register(t, known, registered(sessionID, "person:grace@example.com"))
				}},
				{"a role claim's scope", "ses_claim", func(sessionID string) error {
					return known.RecordClaimScopeWithin(ctx, sessionID, TokenProjects{Named: []string{"PRIV"}}, claim, func(context.Context) (SessionEntry, bool, error) { return entry, true, nil }, nil)
				}},
				{"a clean stop's scope", "ses_stop", func(sessionID string) error {
					return known.RecordStopScopeWithin(ctx, sessionID, standing(entry, true), nil)
				}},
				{"the reaper's last heartbeat", "ses_reaped", func(sessionID string) error {
					return known.recordLastHeartbeat(ctx, sessionID, SessionEntry{UpdatedAt: at.UnixMilli(), CredentialAt: at.UnixMilli(), Projects: []string{"INFRA"}}, nil)
				}},
				{"the daily touch", "ses_daily", func(sessionID string) error {
					return known.touch(ctx, known.watch(), ListEntry{SessionID: sessionID, SessionEntry: SessionEntry{UpdatedAt: at.UnixMilli(), CredentialAt: at.UnixMilli(), Projects: []string{"INFRA"}}}, at)
				}},
			} {
				before := storeAheadOfCopy(t, known, KnownSession{SessionID: writer.sessionID, Title: "stored", Capabilities: []string{"aside"}, Topics: layout.topics,
					LastSeen: at.Add(-knownSessionTouchAge - time.Hour).UnixMilli(), Principal: principal, PrincipalRecorded: true,
					Scope: NewKnownScope(principal, TokenProjects{Named: []string{"INFRA"}}), Expiry: &expiry}, unknown)
				if err := writer.write(writer.sessionID); err != nil {
					t.Fatalf("%s: %v", writer.name, err)
				}
				rescoped := writer.sessionID == "ses_claim" || writer.sessionID == "ses_stop"
				wantTopics := layout.topics
				if rescoped {
					wantTopics = nil
				}
				kv, _ := known.watch().Handle()
				stored, err := kv.ReadFromLeader(ctx, writer.sessionID)
				if err != nil {
					t.Fatalf("read the record after %s: %v", writer.name, err)
				}
				chunked := layout.chunked && !rescoped
				if stored.Revision == before || kvchunk.IsManifest(stored.Value) != chunked {
					t.Fatalf("UNKNOWN: after %s the record is at revision %d (was %d), in chunks %t; want a write of a record in chunks %t",
						writer.name, stored.Revision, before, kvchunk.IsManifest(stored.Value), chunked)
				}
				value, _, _, err := kvchunk.Read(ctx, kv, writer.sessionID, stored.Value, stored.Revision)
				if err != nil {
					t.Fatalf("read the record whole after %s: %v", writer.name, err)
				}
				var kept struct {
					Expiry KnownExpiry     `json:"expiry"`
					Topics []string        `json:"topics"`
					Newer  json.RawMessage `json:"of_a_newer_build"`
				}
				if err := json.Unmarshal(value, &kept); err != nil {
					t.Fatalf("decode the record after %s: %v", writer.name, err)
				}
				if !slices.Equal(kept.Topics, wantTopics) {
					t.Errorf("%s left topics %v, want %v", writer.name, kept.Topics, wantTopics)
				}
				wantExpiry := expiry
				if rescoped {
					wantExpiry.Follows = nil
				}
				if !reflect.DeepEqual(kept.Expiry, wantExpiry) {
					t.Errorf("%s left the walk's evidence %+v, want %+v", writer.name, kept.Expiry, wantExpiry)
				}
				if string(kept.Newer) != string(unknown["of_a_newer_build"]) {
					t.Errorf("%s left a newer build's field %s, want %s", writer.name, kept.Newer, unknown["of_a_newer_build"])
				}
			}
		})
	}
}

func TestARegistrationStandsOnARecordOnlyTheExpiryWalkMoved(t *testing.T) {
	t.Parallel()
	const principal, sessionID = "person:ada@example.com", "ses_walked_under"
	owed := ExpiryCandidate{StreamID: "stream-a", Sequence: 57}
	for _, layout := range []struct {
		name   string
		open   func(t *testing.T, now func() time.Time) *KnownSessions
		topics []string
	}{
		{"a whole record", openKnown, []string{"notifications.team.one"}},
		{"a record in chunks", func(t *testing.T, now func() time.Time) *KnownSessions {
			t.Helper()
			return openKnownOn(t, kvchunktest.SmallPayloadNATS(t), now)
		}, kvchunktest.Topics("one", 400)},
	} {
		for _, row := range []struct {
			name  string
			under func(ctx context.Context, known *KnownSessions) error
			lands bool
		}{
			{"the walk's evidence", func(ctx context.Context, known *KnownSessions) error {
				return known.UpdateExpiry(ctx, sessionID, func(record *KnownSession, _ uint64) error {
					record.Expiry = &KnownExpiry{StreamID: owed.StreamID, Owed: []ExpiryCandidate{owed}}
					return nil
				})
			}, true},
			{"another write's topics", func(ctx context.Context, known *KnownSessions) error {
				return known.UpdateExpiry(ctx, sessionID, func(record *KnownSession, _ uint64) error {
					record.Topics = []string{"notifications.team.another"}
					return nil
				})
			}, false},
			{"another write of the same record", func(_ context.Context, known *KnownSessions) error {
				kv := known.watch().KV()
				held, err := kv.Get(sessionID)
				if err != nil {
					return err
				}
				_, err = kv.Put(sessionID, held.Value())
				return err
			}, false},
		} {
			t.Run(layout.name+" under "+row.name, func(t *testing.T) {
				t.Parallel()
				at := time.Now()
				known := layout.open(t, func() time.Time { return at })
				ctx := testwait.Context(t)
				record := KnownSession{SessionID: sessionID, Topics: layout.topics, Principal: principal}
				if err := register(t, known, record); err != nil {
					t.Fatal(err)
				}
				admission, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				if err := row.under(ctx, known); err != nil {
					t.Fatal(err)
				}
				record.Topics = []string{"notifications.team.two"}
				err = known.RecordRegistrationWithin(ctx, admission, record, nil)
				if row.lands && err != nil || !row.lands && !errors.Is(err, ErrRecordWrittenSince) {
					t.Fatalf("the registration ended %v, want it to land %t, and ErrRecordWrittenSince where it does not", err, row.lands)
				}
				stored, found, readErr := known.Read(ctx, sessionID)
				if readErr != nil || !found {
					t.Fatalf("read the record: found %t, %v", found, readErr)
				}
				if row.lands && (!reflect.DeepEqual(stored.Topics, record.Topics) || !stored.Expiry.Owes(owed.Key())) {
					t.Errorf("the record holds the topics %v and the evidence %+v, want the registration's topics and the walk's %+v", stored.Topics, stored.Expiry, owed)
				}
			})
		}
	}
}

func TestARegistrationOfAKeyStandsOnARecordOnlyTheExpiryWalkMoved(t *testing.T) {
	t.Parallel()
	const ada, eve, sessionID, key = "person:ada@example.com", "person:eve@example.com", "ses_keyed_walked_under", "ada-key-thumbprint"
	owed := ExpiryCandidate{StreamID: "stream-a", Sequence: 57}
	for _, row := range []struct {
		name      string
		held      KnownSession
		cleared   string
		principal string
	}{
		{"a key whose record names no principal", KnownSession{Principal: ada, KeyThumbprint: key}, eve, ada},
		{"a key that another principal holds", KnownSession{Principal: eve, KeyThumbprint: key, KeyPrincipal: ada, KeyPrincipalThumbprint: key}, "", eve},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			known := openKnown(t, stillNow())
			ctx := testwait.Context(t)
			record := row.held
			record.SessionID, record.Topics = sessionID, []string{"notifications.team.one"}
			if err := register(t, known, record); err != nil {
				t.Fatal(err)
			}
			if row.cleared != "" {
				if _, err := known.AdmitRegistration(ctx, sessionID, row.cleared, nil, nil); err != nil {
					t.Fatal(err)
				}
			}
			admission, err := known.AdmitRegistration(ctx, sessionID, row.principal, nil, nil)
			if err != nil || !admission.ClearTried() {
				t.Fatalf("UNKNOWN: the admission asked for proof of the key: %t (%v)", admission.ClearTried(), err)
			}
			if err := known.UpdateExpiry(ctx, sessionID, func(record *KnownSession, _ uint64) error {
				record.Expiry = &KnownExpiry{StreamID: owed.StreamID, Owed: []ExpiryCandidate{owed}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			record.Principal = row.principal
			if err := known.RecordRegistrationWithin(ctx, admission, record, nil); err != nil {
				t.Fatalf("the registration over the walk's write ended %v, want it to land", err)
			}
			if stored, found, err := known.Read(ctx, sessionID); err != nil || !found || !stored.Expiry.Owes(owed.Key()) {
				t.Errorf("the record holds the evidence %+v (found %t, %v), want the walk's %+v", stored.Expiry, found, err, owed)
			}
		})
	}
}

func TestARegistrationRefusesACoveredTopicWrittenSinceItsAdmission(t *testing.T) {
	t.Parallel()
	const principal, sessionID = "person:ada@example.com", "ses_covered_under"
	at := time.Now().Truncate(time.Millisecond)
	known := openKnownOn(t, kvchunktest.SmallPayloadNATS(t), func() time.Time { return at })
	ctx := testwait.Context(t)
	record := KnownSession{SessionID: sessionID, Topics: kvchunktest.Topics("covered", 400), Principal: principal}
	if err := register(t, known, record); err != nil {
		t.Fatal(err)
	}
	kv := known.watch().KV()
	before, err := kv.ReadFromLeader(ctx, sessionID)
	if err != nil || !kvchunk.IsManifest(before.Value) {
		t.Fatalf("read the admitted chunked record: %+v, %v", before, err)
	}
	admission, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	writtenTopics := append(append([]string(nil), record.Topics...), "notifications.team.covered.added")
	changed := record
	changed.Topics = writtenTopics
	if err := register(t, known, changed); err != nil {
		t.Fatalf("write the covered topic: %v", err)
	}
	written, err := kv.ReadFromLeader(ctx, sessionID)
	if err != nil || !kvchunk.IsManifest(written.Value) || written.Revision == before.Revision {
		t.Fatalf("read the intervening chunked write: %+v, %v", written, err)
	}
	var admittedHead, writtenHead KnownSession
	if err := json.Unmarshal(before.Value, &admittedHead); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(written.Value, &writtenHead); err != nil {
		t.Fatal(err)
	}
	if admittedHead.LastSeen != at.UnixMilli() || !reflect.DeepEqual(admittedHead.Topics, []string{"notifications.team.covered.>"}) ||
		!reflect.DeepEqual(admittedHead, writtenHead) {
		t.Fatalf("the covered topic changed the same-millisecond manifest view: admitted %+v, written %+v", admittedHead, writtenHead)
	}
	record.Topics = []string{"notifications.team.registration"}
	if err := known.RecordRegistrationWithin(ctx, admission, record, nil); !errors.Is(err, ErrRecordWrittenSince) {
		t.Errorf("the registration answered %v, want ErrRecordWrittenSince", err)
	}
	after, err := kv.ReadFromLeader(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the record after the registration: %v", err)
	}
	if after.Revision != written.Revision {
		t.Errorf("the refused registration moved the record from revision %d to %d", written.Revision, after.Revision)
	}
	value, _, _, err := kvchunk.Read(ctx, kv, sessionID, after.Value, after.Revision)
	if err != nil {
		t.Fatalf("read the whole record after the registration: %v", err)
	}
	var stored KnownSession
	if err := json.Unmarshal(value, &stored); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored.Topics, writtenTopics) {
		t.Errorf("the registration left the topics %v, want the intervening write's %v", stored.Topics, writtenTopics)
	}
}

func TestARegistrationAdmittedOverLostChunksRefusesALaterWrite(t *testing.T) {
	t.Parallel()
	const principal, sessionID = "person:ada@example.com", "ses_lost_chunks"
	at := time.Now().Truncate(time.Millisecond)
	conn := kvchunktest.SmallPayloadNATS(t)
	known := openKnownOn(t, conn, func() time.Time { return at })
	ctx := testwait.Context(t)
	record := KnownSession{SessionID: sessionID, Topics: kvchunktest.Topics("lost", 400), Principal: principal}
	if err := register(t, known, record); err != nil {
		t.Fatal(err)
	}
	raw := rawKnown(t, conn)
	if err := raw.Delete(kvchunktest.HeadLayout(t, raw, sessionID).Keys()[0]); err != nil {
		t.Fatalf("delete a chunk: %v", err)
	}
	admission, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
	if err != nil {
		t.Fatalf("admit the registration over the damaged record: %v", err)
	}
	changed := record
	changed.Topics = append(append([]string(nil), record.Topics...), "notifications.team.lost.added")
	if err := register(t, known, changed); err != nil {
		t.Fatalf("write the record whole again: %v", err)
	}
	kv := known.watch().KV()
	written, err := kv.ReadFromLeader(ctx, sessionID)
	if err != nil || written.Revision == admission.revision {
		t.Fatalf("read the later write: %+v, %v", written, err)
	}
	record.Title = "delayed registration"
	if err := known.RecordRegistrationWithin(ctx, admission, record, nil); !errors.Is(err, ErrRecordWrittenSince) {
		t.Errorf("the registration answered %v, want ErrRecordWrittenSince", err)
	}
	after, err := kv.ReadFromLeader(ctx, sessionID)
	if err != nil || after.Revision != written.Revision {
		t.Errorf("the record is at revision %d (%v), want the later write's %d", after.Revision, err, written.Revision)
	}
}

func TestAFrontGapIsToldOnceForEachStreamAndSequence(t *testing.T) {
	t.Parallel()
	front := func(streamID string, gone uint64) ExpiryKey {
		return ExpiryKey{StreamID: FrontKeyStream(streamID), Sequence: gone}
	}
	report := func(keys ...ExpiryKey) ExpiryReport { return ExpiryReport{Key: keys[0], Notices: keys} }
	expiry := &KnownExpiry{}
	expiry.Notice(front("stream-a", 9))
	expiry.Notice(front("stream-a", 12))
	if want := []ExpiryKey{front("stream-a", 12)}; !reflect.DeepEqual(expiry.Notices, want) {
		t.Fatalf("two front gaps of one stream wait as %+v, want the newest alone, %+v", expiry.Notices, want)
	}
	expiry.Reports = []ExpiryReport{report(front("stream-a", 12))}
	expiry.Notice(front("stream-a", 12))
	expiry.Notice(front("stream-a", 15))
	if want := []ExpiryKey{front("stream-a", 12), front("stream-a", 15)}; !reflect.DeepEqual(expiry.Notices, want) {
		t.Fatalf("beside the reported gap the record holds %+v, want %+v", expiry.Notices, want)
	}
	expiry.Confirm(front("stream-a", 12))
	if position := expiry.ConfirmedPosition("stream-a"); position != 12 || expiry.EffectivePosition("stream-a", 3, nil) != 12 {
		t.Errorf("after the confirmation the session's position is %d, want 12", position)
	}
	if want := []ExpiryKey{front("stream-a", 15)}; !reflect.DeepEqual(expiry.Notices, want) {
		t.Errorf("the confirmation left the notices %+v, want %+v", expiry.Notices, want)
	}
	expiry.Notices = nil
	expiry.Notice(front("stream-a", 12))
	if len(expiry.Notices) != 0 {
		t.Errorf("a front gap that was confirmed waits again: %+v", expiry.Notices)
	}
	expiry.Notice(front("stream-b", 12))
	if want := []ExpiryKey{front("stream-b", 12)}; !reflect.DeepEqual(expiry.Notices, want) {
		t.Errorf("the front gap at the same sequence of the stream made again waits as %+v, want %+v", expiry.Notices, want)
	}
	if position := expiry.ConfirmedPosition("stream-b"); position != 0 {
		t.Errorf("the confirmation on the old stream gives the position %d on the new one, want none", position)
	}
}

func TestATopicFollowedAgainIsOwedOnlyFromItsLaterBoundary(t *testing.T) {
	t.Parallel()
	const stream, sessionID, topic = "stream-a", "ses_followed_again", "notifications.team.again"
	at := time.Now()
	known := openKnown(t, func() time.Time { return at })
	ctx := testwait.Context(t)
	follow := func(after uint64, topics ...string) {
		t.Helper()
		if err := register(t, known, KnownSession{SessionID: sessionID, Topics: topics, Expiry: &KnownExpiry{StreamID: stream, RegisteredAfter: after}}); err != nil {
			t.Fatalf("register with the topics %v: %v", topics, err)
		}
	}
	follow(5)
	follow(10, topic)
	if err := known.UpdateExpiry(ctx, sessionID, func(record *KnownSession, _ uint64) error {
		record.Topics = nil
		return nil
	}); err != nil {
		t.Fatalf("take the topic away: %v", err)
	}
	follow(20, topic)
	record, found, err := known.Read(ctx, sessionID)
	if err != nil || !found {
		t.Fatalf("read the record: found %t, %v", found, err)
	}
	if want := []ExpiryFollow{{Topic: topic, AfterSequence: 20}}; !reflect.DeepEqual(record.Expiry.Follows, want) {
		t.Errorf("the record holds the boundaries %+v, want %+v", record.Expiry.Follows, want)
	}
	for sequence, followed := range map[uint64]bool{15: false, 20: false, 21: true} {
		if got := record.Expiry.Followed(stream, topic, sequence); got != followed {
			t.Errorf("a message at %d counts as followed: %t, want %t", sequence, got, followed)
		}
	}
}

func TestAWriteOverARecordThatCannotBeReadOwesItsSessionOneNotice(t *testing.T) {
	t.Parallel()
	const principal, sessionID, added = "person:ada@example.com", "ses_unreadable", "notifications.team.unreadable.added"
	topics := kvchunktest.Topics("unreadable", 400)
	registered := func(principal string) KnownSession {
		return KnownSession{SessionID: sessionID, Topics: append(slices.Clone(topics), added), Principal: principal,
			Expiry: &KnownExpiry{StreamID: "stream-a", RegisteredAfter: 90}}
	}
	for _, row := range []struct {
		name  string
		fresh bool
		head  string
		write func(t *testing.T, ctx context.Context, known *KnownSessions) error
	}{
		{"a registration", false, "", func(t *testing.T, _ context.Context, known *KnownSessions) error {
			return register(t, known, registered(principal))
		}},
		{"a registration over a head that is no record", true, "{", func(t *testing.T, _ context.Context, known *KnownSessions) error {
			return register(t, known, registered(principal))
		}},
		{"a registration at a listener whose copy dropped the record", true, "", func(t *testing.T, _ context.Context, known *KnownSessions) error {
			return register(t, known, registered(principal))
		}},
		{"a registration by another principal", false, "", func(t *testing.T, _ context.Context, known *KnownSessions) error {
			return register(t, known, registered("person:grace@example.com"))
		}},
		{"a registration by another principal at a listener whose copy dropped the record", true, "", func(t *testing.T, _ context.Context, known *KnownSessions) error {
			return register(t, known, registered("person:grace@example.com"))
		}},
		{"a change of the followed topics", false, "", func(_ *testing.T, ctx context.Context, known *KnownSessions) error {
			return known.ReconcileTopicsWithin(ctx, sessionID, SessionEntry{}, true, func(context.Context) ([]string, bool, error) { return append(slices.Clone(topics), added), true, nil }, nil, nil)
		}},
		{"a clean stop's touch", false, "", func(_ *testing.T, ctx context.Context, known *KnownSessions) error {
			return known.TouchWithin(ctx, sessionID, registrationNaming(), nil)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			at := time.Now().Truncate(time.Millisecond)
			conn := kvchunktest.SmallPayloadNATS(t)
			known := openKnownOn(t, conn, func() time.Time { return at })
			ctx := testwait.Context(t)
			if err := register(t, known, KnownSession{SessionID: sessionID, Topics: topics, Principal: principal,
				Expiry: &KnownExpiry{StreamID: "stream-a", RegisteredAfter: 7}}); err != nil {
				t.Fatal(err)
			}
			raw := rawKnown(t, conn)
			if err := raw.Delete(kvchunktest.HeadLayout(t, raw, sessionID).Keys()[0]); err != nil {
				t.Fatalf("delete a chunk: %v", err)
			}
			if row.head != "" {
				if _, err := raw.Put(sessionID, []byte(row.head)); err != nil {
					t.Fatalf("write %q over the record's head: %v", row.head, err)
				}
			}
			head, err := raw.Get(sessionID)
			if err != nil {
				t.Fatalf("read the record's head: %v", err)
			}
			if row.fresh {
				known = openKnownOn(t, conn, func() time.Time { return at })
				if _, held := known.Get(sessionID); held {
					t.Fatal("UNKNOWN: a listener that starts over the damaged record holds it")
				}
			}
			admission, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
			if err != nil {
				t.Fatalf("admit a registration over the damaged record: %v", err)
			}
			if admission.Holds(TokenProjects{}, false, "") {
				t.Error("the admission holds a record that could not be read, so an unchanged heartbeat leaves it damaged")
			}
			if err := row.write(t, ctx, known); err != nil {
				t.Fatalf("%s over the damaged record: %v", row.name, err)
			}
			want := []ExpiryKey{{StreamID: DamagedRecordStream, Sequence: head.Revision()}}
			for _, when := range []string{"after " + row.name, "after the next registration"} {
				kv := known.watch().KV()
				stored, err := kv.ReadFromLeader(ctx, sessionID)
				if err != nil {
					t.Fatalf("%s: read the record's head: %v", when, err)
				}
				prior, err := known.priorOf(ctx, kv, sessionID, stored)
				record := prior.record
				if err != nil || record.Expiry == nil {
					t.Fatalf("%s: read the record whole: %+v, %v", when, record.Expiry, err)
				}
				if record.Expiry.RegisteredAfter != 0 || len(record.Expiry.Follows) != 0 || !reflect.DeepEqual(record.Expiry.Notices, want) {
					t.Errorf("%s the record holds %+v, want no boundary and the one notice %+v", when, *record.Expiry, want)
				}
				next := registered(principal)
				next.Topics = record.Topics
				if err := register(t, known, next); err != nil {
					t.Fatalf("register again: %v", err)
				}
			}
		})
	}
}

func TestARegistrationRetriesOnlyAcrossExpiryWritesOfItsAdmittedRecord(t *testing.T) {
	t.Parallel()
	const principal, sessionID = "person:ada@example.com", "ses_expiry_origin"
	for _, layout := range []struct {
		name   string
		topics []string
	}{
		{"whole", []string{"notifications.team.origin"}},
		{"chunked", kvchunktest.Topics("origin", 400)},
	} {
		for _, row := range []struct {
			name    string
			rewrite string
			revert  bool
			lands   bool
		}{
			{name: "expiry writes", lands: true},
			{name: "expiry restored", revert: true, lands: true},
			{name: "identical put", rewrite: "put"},
			{name: "put after expiry", rewrite: "put_after"},
			{name: "compare-and-swap after expiry", rewrite: "cas_after"},
			{name: "identical compare-and-swap", rewrite: "cas"},
			{name: "newer field", rewrite: "unknown"},
		} {
			t.Run(layout.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				at := time.Now().Truncate(time.Millisecond)
				known := openKnownOn(t, kvchunktest.SmallPayloadNATS(t), func() time.Time { return at })
				ctx := testwait.Context(t)
				record := KnownSession{SessionID: sessionID, Topics: layout.topics, Principal: principal}
				if err := register(t, known, record); err != nil {
					t.Fatal(err)
				}
				update := func(sequence uint64) {
					t.Helper()
					if err := known.UpdateExpiry(ctx, sessionID, func(record *KnownSession, _ uint64) error {
						record.Expiry = &KnownExpiry{StreamID: "stream-a", RegisteredAfter: sequence}
						return nil
					}); err != nil {
						t.Fatalf("write expiry sequence %d: %v", sequence, err)
					}
				}
				update(1)
				admission, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				kv := known.watch().KV()
				switch row.rewrite {
				case "put", "cas":
					head, err := kv.ReadFromLeader(ctx, sessionID)
					if err != nil {
						t.Fatal(err)
					}
					if row.rewrite == "put" {
						_, err = kv.PutWithin(ctx, sessionID, head.Value)
					} else {
						_, err = kv.UpdateWithin(ctx, sessionID, head.Value, head.Revision)
					}
					if err != nil {
						t.Fatalf("rewrite the same record: %v", err)
					}
				case "unknown":
					head, err := kv.ReadFromLeader(ctx, sessionID)
					if err != nil {
						t.Fatal(err)
					}
					prior, err := known.priorOf(ctx, kv, sessionID, head)
					if err != nil {
						t.Fatal(err)
					}
					if prior.unknown == nil {
						prior.unknown = make(map[string]json.RawMessage)
					}
					prior.unknown["newer_field"] = json.RawMessage(`{"kept":true}`)
					value, err := store.EncodeKeeping(prior.record, prior.unknown)
					if err != nil {
						t.Fatal(err)
					}
					watcher := known.watch()
					_, epoch := watcher.Handle()
					written, err := known.writeRecord(ctx, watcher, kv, epoch, sessionID, prior.record, value, prior.unknown, prior.layout,
						func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error) {
							return kv.UpdateWithin(ctx, sessionID, value, prior.revision)
						}, nil)
					if err != nil || !written.Stored {
						t.Fatalf("write the newer field: %+v, %v", written, err)
					}
				}
				update(2)
				if row.revert {
					update(1)
				} else {
					update(3)
				}
				if row.rewrite == "put_after" || row.rewrite == "cas_after" {
					head, err := kv.ReadFromLeader(ctx, sessionID)
					if err != nil {
						t.Fatal(err)
					}
					if row.rewrite == "put_after" {
						_, err = kv.PutWithin(ctx, sessionID, head.Value)
					} else {
						_, err = kv.UpdateWithin(ctx, sessionID, head.Value, head.Revision)
					}
					if err != nil {
						t.Fatalf("rewrite the expiry writer's record: %v", err)
					}
				}
				before, err := kv.ReadFromLeader(ctx, sessionID)
				if err != nil {
					t.Fatal(err)
				}
				record.Title = "delayed registration"
				err = known.RecordRegistrationWithin(ctx, admission, record, nil)
				if row.lands && err != nil || !row.lands && !errors.Is(err, ErrRecordWrittenSince) {
					t.Errorf("the registration answered %v, want it to land %t and ErrRecordWrittenSince otherwise", err, row.lands)
				}
				after, err := kv.ReadFromLeader(ctx, sessionID)
				if err != nil {
					t.Fatal(err)
				}
				if !row.lands && after.Revision != before.Revision {
					t.Errorf("the refused registration moved revision %d to %d", before.Revision, after.Revision)
				}
				value, _, _, err := kvchunk.Read(ctx, kv, sessionID, after.Value, after.Revision)
				if err != nil {
					t.Fatal(err)
				}
				var stored KnownSession
				if err := json.Unmarshal(value, &stored); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(stored.Topics, layout.topics) || stored.Expiry == nil {
					t.Fatalf("the record lost its topics or expiry: %+v", stored)
				}
				if row.lands && stored.Title != record.Title {
					t.Errorf("the registration left the title %q, want %q", stored.Title, record.Title)
				}
				if row.rewrite == "unknown" {
					var fields map[string]json.RawMessage
					if err := json.Unmarshal(value, &fields); err != nil {
						t.Fatal(err)
					}
					if string(fields["newer_field"]) != `{"kept":true}` {
						t.Errorf("the record left the newer field %s, want it preserved", fields["newer_field"])
					}
				}
			})
		}
	}
}

func TestTheOldestOwedMessageIsTheFirstOneOfTheStreamThatIsStillStored(t *testing.T) {
	t.Parallel()
	const stream, another = "stream-a", "stream-b"
	record := &KnownExpiry{Owed: []ExpiryCandidate{
		{StreamID: stream, Sequence: 40, AccessFacts: ExpiryAccessFacts{Projects: []string{"A"}}},
		{StreamID: another, Sequence: 5, AccessFacts: ExpiryAccessFacts{Projects: []string{"A"}}},
		{StreamID: stream, Sequence: 10, AccessFacts: ExpiryAccessFacts{Projects: []string{"B"}}, Behind: []ExpiryBehind{{Sequence: 20}, {Sequence: 60}}},
	}}
	for _, tc := range []struct {
		name   string
		record *KnownExpiry
		stream string
		from   uint64
		want   uint64
	}{
		{name: "from the start of the stream", record: record, stream: stream, from: 1, want: 10},
		{name: "from the message itself", record: record, stream: stream, from: 10, want: 10},
		{name: "after the first one, which another one is behind", record: record, stream: stream, from: 11, want: 20},
		{name: "after the first of those behind", record: record, stream: stream, from: 21, want: 40},
		{name: "after all but the last of those behind", record: record, stream: stream, from: 41, want: 60},
		{name: "after all of them", record: record, stream: stream, from: 61},
		{name: "in another stream", record: record, stream: another, from: 1, want: 5},
		{name: "in a stream that the record does not name", record: record, stream: "stream-c", from: 1},
		{name: "in no record", stream: stream, from: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.record.OldestOwed(tc.stream, tc.from); got != tc.want {
				t.Errorf("the oldest owed message of %s from %d on is %d, want %d", tc.stream, tc.from, got, tc.want)
			}
		})
	}
}

func TestTheExpiryPartOfARecordInChunksIsRead(t *testing.T) {
	t.Parallel()
	const stream, sessionID, damaged = "stream-a", "ses_owed_in_chunks", "ses_owed_damaged"
	conn := kvchunktest.SmallPayloadNATS(t)
	known := openKnownOn(t, conn, stillNow())
	raw := rawKnown(t, conn)
	for _, id := range []string{sessionID, damaged} {
		if err := register(t, known, KnownSession{SessionID: id, Topics: kvchunktest.Topics("owed", 400)}); err != nil {
			t.Fatalf("record %s: %v", id, err)
		}
		if err := known.UpdateExpiry(testwait.Context(t), id, func(record *KnownSession, _ uint64) error {
			record.Expiry = &KnownExpiry{Owed: []ExpiryCandidate{{StreamID: stream, Sequence: 7}}}
			return nil
		}); err != nil {
			t.Fatalf("record what %s is owed: %v", id, err)
		}
	}
	if err := raw.Delete(kvchunktest.HeadLayout(t, raw, damaged).Keys()[0]); err != nil {
		t.Fatalf("delete a chunk of the record of %s: %v", damaged, err)
	}
	record, err := known.ReadWhole(testwait.Context(t), sessionID)
	if err != nil || record.Expiry.OldestOwed(stream, 1) != 7 {
		t.Errorf("the record in chunks answers %+v, %v, want the owed message 7", record.Expiry, err)
	}
	if record, err := known.ReadWhole(testwait.Context(t), damaged); !errors.Is(err, kvchunk.ErrDamaged) {
		t.Errorf("the record with a lost chunk answers %+v, %v, want kvchunk.ErrDamaged", record.Expiry, err)
	}
	if record, err := known.ReadWhole(testwait.Context(t), "ses_owed_no_record"); err != nil || record.Expiry != nil {
		t.Errorf("a session with no record answers %+v, %v, want nothing", record.Expiry, err)
	}
	var unopened *KnownSessions
	if _, err := unopened.ReadWhole(testwait.Context(t), sessionID); !errors.Is(err, ErrKnownSessionsUnavailable) {
		t.Errorf("a store that is not open answers %v, want ErrKnownSessionsUnavailable", err)
	}
}

func TestAnInterestRemovalStillFencesARegistrationAfterExpiryWrites(t *testing.T) {
	t.Parallel()
	const sessionID, principal = "ses_removed_before_expiry", "person:ada@example.com"
	const kept = "notifications.team.kept"
	for _, topics := range [][]string{{kept}, kvchunktest.Topics("kept", 400)} {
		t.Run(fmt.Sprintf("topics_%d", len(topics)), func(t *testing.T) {
			t.Parallel()
			known := openKnownOn(t, kvchunktest.SmallPayloadNATS(t), stillNow())
			ctx := testwait.Context(t)
			record := KnownSession{SessionID: sessionID, Topics: topics, Principal: principal, Scope: NewKnownScope(principal, TokenProjects{Named: []string{"PUB"}})}
			if err := register(t, known, record); err != nil {
				t.Fatal(err)
			}
			admission, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			rowTopics := slices.Clone(topics)
			if err := known.ReconcileTopicsWithin(ctx, sessionID, registrationNaming("PUB"), true, func(context.Context) ([]string, bool, error) { return rowTopics, true, nil }, nil, nil); err != nil {
				t.Fatal(err)
			}
			for _, sequence := range []uint64{57, 58} {
				if err := known.UpdateExpiry(ctx, sessionID, func(record *KnownSession, _ uint64) error {
					record.Expiry = &KnownExpiry{StreamID: "stream-a", Owed: []ExpiryCandidate{{StreamID: "stream-a", Sequence: sequence}}}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			record.Topics = append(slices.Clone(topics), "notifications.team.removed")
			before := storedRevision(t, known, sessionID)
			if err := known.RecordRegistrationWithin(ctx, admission, record, nil); !errors.Is(err, ErrRecordWrittenSince) {
				t.Fatalf("the registration behind the removal and expiry writes answered %v; want ErrRecordWrittenSince", err)
			}
			stored, revision, _, found, err := known.ReadFullWithin(ctx, sessionID, admission)
			if err != nil || !found || revision != before || !slices.Equal(stored.Topics, rowTopics) ||
				stored.Expiry == nil || !stored.Expiry.Owes(ExpiryKey{StreamID: "stream-a", Sequence: 58}) {
				t.Errorf("the refused registration left %+v at %d, found %t, %v; want revision %d, only the retained topics, and expiry sequence 58", stored, revision, found, err, before)
			}
		})
	}
}

type expiryMovesAdmissionRead struct {
	nats.KeyValue
	base   bus.KeyValue
	target string
	armed  atomic.Bool
	move   func(context.Context) error
}

func (r *expiryMovesAdmissionRead) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	entry, err := r.base.NewestFromLeader(ctx, key)
	if err == nil && key == r.target && r.armed.CompareAndSwap(true, false) {
		if err := r.move(ctx); err != nil {
			return nil, err
		}
	}
	return entry, err
}

func TestAnAdmissionThatFollowsAMovedChunkedHeadKeepsTheExpiryOrigin(t *testing.T) {
	t.Parallel()
	const principal, sessionID = "person:ada@example.com", "ses_moved_expiry_origin"
	for _, mode := range []string{"expiry_during_hydration", "control_head_does_not_move", "control_ordinary_write_after_hydration"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			at := time.Now().Truncate(time.Millisecond)
			conn := kvchunktest.SmallPayloadNATS(t)
			known := openKnownOn(t, conn, func() time.Time { return at })
			writer := openKnownOn(t, conn, func() time.Time { return at })
			ctx := testwait.Context(t)
			record := KnownSession{SessionID: sessionID, Title: "the admitted registration", Topics: kvchunktest.Topics("hydrated_origin", 400), Principal: principal}
			if err := register(t, known, record); err != nil {
				t.Fatal(err)
			}
			base := known.watch().KV()
			original, err := base.ReadFromLeader(ctx, sessionID)
			if err != nil {
				t.Fatal(err)
			}
			layout, err := kvchunk.ReadLayout(original.Value)
			if err != nil || !layout.Chunked() {
				t.Fatalf("the original record must have real chunks: %+v, %v", layout, err)
			}
			update := func(ctx context.Context, sequence uint64) error {
				return writer.UpdateExpiry(ctx, sessionID, func(held *KnownSession, _ uint64) error {
					held.Expiry = &KnownExpiry{StreamID: "hydrated-stream", RegisteredAfter: sequence}
					return nil
				})
			}
			var movedRevision atomic.Uint64
			reads := &expiryMovesAdmissionRead{KeyValue: base.Legacy(), base: base, target: sessionID}
			reads.move = func(ctx context.Context) error {
				if err := update(ctx, 1); err != nil {
					return err
				}
				newer, err := base.ReadFromLeader(ctx, sessionID)
				if err != nil {
					return err
				}
				movedRevision.Store(newer.Revision)
				for _, key := range layout.Keys() {
					if err := rawKnown(t, conn).Delete(key); err != nil {
						return err
					}
				}
				return nil
			}
			useKnownKV(t, known, reads)
			if mode != "control_head_does_not_move" {
				reads.armed.Store(true)
			}
			admission, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
			if err != nil {
				t.Fatalf("admit the registration while its original chunks leave: %v", err)
			}
			if mode == "control_head_does_not_move" {
				if admission.Revision() != original.Revision || movedRevision.Load() != 0 {
					t.Fatalf("the stable-head control moved from revision %d to %d", original.Revision, admission.Revision())
				}
			} else if movedRevision.Load() <= original.Revision || admission.Revision() != movedRevision.Load() {
				t.Fatalf("the admission did not follow the newer expiry head: original %d, moved %d, admission %d", original.Revision, movedRevision.Load(), admission.Revision())
			}
			if mode == "control_ordinary_write_after_hydration" {
				head, err := base.ReadFromLeader(ctx, sessionID)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := base.UpdateWithin(ctx, sessionID, head.Value, head.Revision); err != nil {
					t.Fatalf("the ordinary identical rewrite: %v", err)
				}
			}
			if err := update(ctx, 2); err != nil {
				t.Fatal(err)
			}
			before, err := base.ReadFromLeader(ctx, sessionID)
			if err != nil {
				t.Fatal(err)
			}
			record.Title = "the completed delayed registration"
			err = known.RecordRegistrationWithin(ctx, admission.WroteRow(), record, nil)
			refused := mode == "control_ordinary_write_after_hydration"
			if refused && !errors.Is(err, ErrRecordWrittenSince) || !refused && err != nil {
				t.Errorf("the delayed registration answered %v, want expiry-only continuation unless an ordinary write intervened (%t)", err, refused)
			}
			after, readErr := base.ReadFromLeader(ctx, sessionID)
			if readErr != nil {
				t.Fatal(readErr)
			}
			value, _, _, readErr := kvchunk.Read(ctx, base, sessionID, after.Value, after.Revision)
			if readErr != nil {
				t.Fatal(readErr)
			}
			var stored KnownSession
			if err := json.Unmarshal(value, &stored); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(stored.Topics, record.Topics) || stored.Expiry == nil || stored.Expiry.RegisteredAfter != 2 {
				t.Errorf("the delayed registration lost full topics or the latest expiry: %+v", stored)
			}
			if refused {
				if after.Revision != before.Revision || stored.Title != "the admitted registration" {
					t.Errorf("the refused registration replaced the ordinary writer at revision %d with %d", before.Revision, after.Revision)
				}
			} else if after.Revision <= before.Revision || stored.Title != record.Title {
				t.Errorf("the expiry-only chain refused the delayed registration: revision %d to %d, title %q", before.Revision, after.Revision, stored.Title)
			}
		})
	}
}

func TestADamagedPrincipalClearKeepsMissingTopicHistoryAcrossExpiryRetries(t *testing.T) {
	t.Parallel()
	const (
		sessionID                     = "ses_damaged_clear_expiry_retry"
		streamID                      = "stream-a"
		priorPrincipal, nextPrincipal = "person:ada@example.com", "person:grace@example.com"
		priorKey, nextKey             = "ada-key-thumbprint", "grace-key-thumbprint"
		oldProof                      = "old-continuity-proof"
		keptTopic                     = "notifications.team.damaged.kept"
		addedTopic                    = "notifications.team.damaged.added"

		priorRegisteredAfter uint64 = 10
		unreadSeq            uint64 = 25
		retryRegisteredAfter uint64 = 40
		walkOwedSeq          uint64 = 57
	)
	proofSum := sha256.Sum256([]byte(oldProof))
	oldProofHash := hex.EncodeToString(proofSum[:])
	baseTopics := append([]string{keptTopic}, kvchunktest.Topics("damaged_clear", 400)...)
	unread := ExpiryCandidate{StreamID: streamID, Sequence: unreadSeq, AccessFacts: ExpiryAccessFacts{Projects: []string{"PUB"}}}
	interveningOwed := ExpiryCandidate{StreamID: streamID, Sequence: walkOwedSeq, AccessFacts: ExpiryAccessFacts{Projects: []string{"INFRA"}}}

	for _, row := range []struct {
		name          string
		damage        string
		intervening   string
		confirmDamage bool
		wantRefused   bool
	}{
		{"incompatible_body_with_expiry_confirm_and_owe", "incompatible_body", "expiry", true, false},
		{"incompatible_body_with_expiry_owe", "incompatible_body", "expiry", false, false},
		{"missing_chunk_with_expiry_confirm_and_owe", "missing_chunk", "expiry", true, false},
		{"control_incompatible_body_without_intervening_write", "incompatible_body", "none", false, false},
		{"control_undamaged_with_expiry_write", "none", "expiry", false, false},
		{"control_incompatible_body_with_ordinary_write", "incompatible_body", "ordinary", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			at := time.Now().Truncate(time.Millisecond)
			conn := kvchunktest.SmallPayloadNATS(t)
			ctx := testwait.Context(t)
			seeder := openKnownOn(t, conn, func() time.Time { return at })
			if err := register(t, seeder, KnownSession{
				SessionID:     sessionID,
				Title:         "prior registration",
				Topics:        baseTopics,
				Principal:     priorPrincipal,
				KeyThumbprint: priorKey,
				ProofHash:     oldProofHash,
				Scope:         NewKnownScope(priorPrincipal, TokenProjects{Named: []string{"PUB"}}),
				Expiry:        &KnownExpiry{StreamID: streamID, RegisteredAfter: priorRegisteredAfter},
			}); err != nil {
				t.Fatal(err)
			}
			if err := seeder.UpdateExpiry(ctx, sessionID, func(record *KnownSession, _ uint64) error {
				expiry := *record.Expiry
				expiry.Owed = slices.Clone(expiry.Owed)
				expiry.Owe(unread)
				record.Expiry = &expiry
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			seederKV := seeder.watch().KV()
			original, err := seederKV.ReadFromLeader(ctx, sessionID)
			if err != nil || !kvchunk.IsManifest(original.Value) {
				t.Fatalf("read the seeded chunked head: %+v, %v", original, err)
			}
			prior, err := seeder.priorOf(ctx, seederKV, sessionID, original)
			beforeDamage := prior.record
			if err != nil || !prior.found || !prior.full || beforeDamage.Expiry == nil ||
				!beforeDamage.Expiry.Followed(streamID, keptTopic, unreadSeq) ||
				!beforeDamage.Expiry.Owes(unread.Key()) {
				t.Fatalf("the seeded full record does not owe and follow %d on %s before damage: found %t, full %t, expiry %+v, %v",
					unreadSeq, keptTopic, prior.found, prior.full, beforeDamage.Expiry, err)
			}
			damagedRevision := original.Revision
			switch row.damage {
			case "incompatible_body":
				whole, _, _, err := kvchunk.Read(ctx, seederKV, sessionID, original.Value, original.Revision)
				if err != nil {
					t.Fatalf("read the seeded chunked body: %v", err)
				}
				var body map[string]json.RawMessage
				if err := json.Unmarshal(whole, &body); err != nil {
					t.Fatal(err)
				}
				body["title"] = json.RawMessage("42")
				full, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				var head KnownSession
				if err := json.Unmarshal(original.Value, &head); err != nil {
					t.Fatal(err)
				}
				head.Expiry = nil
				view, err := json.Marshal(head)
				if err != nil {
					t.Fatal(err)
				}
				written, err := kvchunk.Write(ctx, seederKV, sessionID, full, func(int) ([]byte, error) {
					return view, nil
				}, kvchunk.Layout{}, func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error) {
					return kv.UpdateWithin(ctx, sessionID, value, original.Revision)
				}, func() time.Time { return at }, seeder.logger(), knownRecord, nil)
				if err != nil || !written.Stored || !written.Layout.Chunked() || written.Layout.Chunks < 2 {
					t.Fatalf("store the checksum-valid incompatible chunked body: %+v, %v", written, err)
				}
				damagedRevision = written.Revision
				afterDamage, err := seederKV.ReadFromLeader(ctx, sessionID)
				if err != nil {
					t.Fatal(err)
				}
				joined, joinedLayout, rev, err := kvchunk.Read(ctx, seederKV, sessionID, afterDamage.Value, afterDamage.Revision)
				if err != nil || rev != written.Revision || joinedLayout != written.Layout || !bytes.Equal(joined, full) {
					t.Fatalf("the incompatible chunks did not join with valid checksum: rev %d, layout %+v, %v", rev, joinedLayout, err)
				}
				var decoded KnownSession
				decodeErr := json.Unmarshal(joined, &decoded)
				var typed *json.UnmarshalTypeError
				if !errors.As(decodeErr, &typed) || typed.Field != "title" && !strings.HasSuffix(typed.Field, ".title") {
					t.Fatalf("the joined body did not fail on its incompatible title: %v", decodeErr)
				}
			case "missing_chunk":
				raw := rawKnown(t, conn)
				if err := raw.Delete(kvchunktest.HeadLayout(t, raw, sessionID).Keys()[0]); err != nil {
					t.Fatalf("delete a chunk: %v", err)
				}
			}

			clearing := openKnownOn(t, conn, func() time.Time { return at })
			base := clearing.watch().KV()
			admission, err := clearing.AdmitRegistration(ctx, sessionID, nextPrincipal, nil, func(admitted Admission) (StandingEntry, error) {
				key, _, issueProof, rekey := admitted.RegistrationKey(nextKey, oldProof, false)
				if !issueProof || rekey != RekeyByProof || key != nextKey {
					return nil, fmt.Errorf("old proof did not authorize rekey: key %q, issueProof %t, rekey %q", key, issueProof, rekey)
				}
				return nil, nil
			})
			if err != nil || !admission.ClearTried() {
				t.Fatalf("admit %s with old proof: clearTried %t, %v", nextPrincipal, admission.ClearTried(), err)
			}

			switch row.intervening {
			case "expiry":
				if err := clearing.UpdateExpiry(ctx, sessionID, func(record *KnownSession, revision uint64) error {
					var expiry KnownExpiry
					if record.Expiry != nil {
						expiry = *record.Expiry
						expiry.Owed = slices.Clone(expiry.Owed)
						expiry.Notices = slices.Clone(expiry.Notices)
						expiry.Reports = slices.Clone(expiry.Reports)
						expiry.Confirmed = slices.Clone(expiry.Confirmed)
					}
					if row.confirmDamage {
						report, _ := expiry.Report(func(ExpiryAccessFacts) bool { return true }, ExpiryReportKey(revision), time.Time{})
						if report == nil {
							return errors.New("expected damage notice to report before confirmation")
						}
						expiry.Confirm(report.Key)
					}
					expiry.Owe(interveningOwed)
					record.Expiry = &expiry
					return nil
				}); err != nil {
					t.Fatalf("intervening expiry update: %v", err)
				}
			case "ordinary":
				if err := clearing.UpdateExpiry(ctx, sessionID, func(record *KnownSession, _ uint64) error {
					record.Title = "intervening ordinary write"
					return nil
				}); err != nil {
					t.Fatalf("intervening ordinary write: %v", err)
				}
			}

			beforeReg, err := base.ReadFromLeader(ctx, sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if row.intervening != "none" && beforeReg.Revision <= admission.Revision() {
				t.Fatalf("the intervening %s write did not move the record past revision %d", row.intervening, admission.Revision())
			}

			nextRecord := KnownSession{
				SessionID:     sessionID,
				Title:         "next registration",
				Topics:        []string{keptTopic, addedTopic},
				Principal:     nextPrincipal,
				KeyThumbprint: nextKey,
				Scope:         NewKnownScope(nextPrincipal, TokenProjects{Named: []string{"PUB"}}),
				Expiry:        &KnownExpiry{StreamID: streamID, RegisteredAfter: retryRegisteredAfter},
			}
			err = clearing.RecordRegistrationWithin(ctx, admission, nextRecord, nil)
			if row.wantRefused {
				if !errors.Is(err, ErrRecordWrittenSince) {
					t.Fatalf("registration after ordinary write answered %v; want ErrRecordWrittenSince", err)
				}
			} else if err != nil {
				t.Fatalf("registration answered %v; want nil", err)
			}

			after, err := base.ReadFromLeader(ctx, sessionID)
			if err != nil {
				t.Fatal(err)
			}
			value, _, _, err := kvchunk.Read(ctx, base, sessionID, after.Value, after.Revision)
			if err != nil {
				t.Fatal(err)
			}
			var stored KnownSession
			if err := json.Unmarshal(value, &stored); err != nil {
				t.Fatal(err)
			}
			if row.wantRefused {
				if after.Revision != beforeReg.Revision || stored.Title != "intervening ordinary write" || stored.Principal != "" {
					t.Errorf("the refused registration changed revision %d to %d (%+v)", beforeReg.Revision, after.Revision, stored)
				}
				return
			}
			if after.Revision <= beforeReg.Revision || stored.Principal != nextPrincipal || stored.KeyThumbprint != nextKey || !slices.Equal(stored.Topics, nextRecord.Topics) {
				t.Fatalf("registration did not store its record over revision %d: revision %d, stored %+v", beforeReg.Revision, after.Revision, stored)
			}
			if stored.Expiry == nil {
				t.Fatal("stored record lost its expiry state")
			}
			if row.damage == "none" {
				wantFollows := []ExpiryFollow{{Topic: addedTopic, AfterSequence: retryRegisteredAfter}}
				if !reflect.DeepEqual(stored.Expiry.Follows, wantFollows) {
					t.Errorf("undamaged control holds follows %+v; want %+v", stored.Expiry.Follows, wantFollows)
				}
				if !stored.Expiry.Followed(streamID, keptTopic, unreadSeq) {
					t.Errorf("undamaged control stopped covering prior message %d on %s: %+v", unreadSeq, keptTopic, *stored.Expiry)
				}
				if stored.Expiry.Followed(streamID, addedTopic, unreadSeq) || !stored.Expiry.Followed(streamID, addedTopic, retryRegisteredAfter+1) {
					t.Errorf("undamaged control did not bound new topic %s at %d: %+v", addedTopic, retryRegisteredAfter, *stored.Expiry)
				}
				if !stored.Expiry.Owes(unread.Key()) {
					t.Errorf("undamaged control lost earlier owed message %+v: %+v", unread.Key(), *stored.Expiry)
				}
			} else {
				if len(stored.Expiry.Follows) != 0 {
					t.Errorf("damaged clear invented follow boundaries %+v; want none", stored.Expiry.Follows)
				}
				if !stored.Expiry.Followed(streamID, keptTopic, unreadSeq) {
					t.Errorf("message %d on %s is no longer covered after damaged-clear registration: %+v", unreadSeq, keptTopic, *stored.Expiry)
				}
				if stored.Expiry.RegisteredAfter != 0 {
					t.Errorf("damaged clear kept RegisteredAfter %d; want 0", stored.Expiry.RegisteredAfter)
				}
			}
			if row.intervening == "expiry" && !stored.Expiry.Owes(interveningOwed.Key()) {
				t.Errorf("registration lost intervening expiry state %+v: %+v", interveningOwed.Key(), *stored.Expiry)
			}
			var wantNotices []ExpiryKey
			if row.damage != "none" && !row.confirmDamage {
				wantNotices = []ExpiryKey{{StreamID: DamagedRecordStream, Sequence: damagedRevision}}
			}
			if !slices.Equal(stored.Expiry.Notices, wantNotices) {
				t.Errorf("stored notices = %+v; want %+v", stored.Expiry.Notices, wantNotices)
			}
			if row.confirmDamage && !stored.Expiry.Told {
				t.Errorf("registration lost Told state from intervening confirmation: %+v", *stored.Expiry)
			}
		})
	}
}
