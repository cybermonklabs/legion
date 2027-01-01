package session

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk/kvchunktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
		return facts
	}
	for i, owed := range sets() {
		record := &KnownExpiry{Owed: []ExpiryCandidate{{StreamID: "stream-a", Sequence: 3, AccessFacts: owed}}}
		for j, next := range sets() {
			if got := record.Covers(ExpiryCandidate{StreamID: "stream-a", Sequence: 7, AccessFacts: next}); got != (i == j) {
				t.Errorf("a message that asks %+v covers one that asks %+v: %t, want %t", owed.Asks, next.Asks, got, i == j)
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
					return known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Title: "followed", Topics: layout.topics}, nil)
				}},
				{"a clean stop's touch", "ses_touch", func(sessionID string) error { return known.TouchWithin(ctx, sessionID, nil) }},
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
					return known.recordLastHeartbeat(ctx, sessionID, at.UnixMilli(), nil)
				}},
				{"the daily touch", "ses_daily", func(sessionID string) error {
					return known.touch(ctx, known.watch(), ListedSession{SessionID: sessionID, UpdatedAt: at.UnixMilli()}, at)
				}},
			} {
				before := storeAheadOfCopy(t, known, KnownSession{SessionID: writer.sessionID, Title: "stored", Capabilities: []string{"aside"}, Topics: layout.topics,
					LastSeen: at.Add(-knownSessionTouchAge - time.Hour).UnixMilli(), Principal: principal, PrincipalRecorded: true,
					Scope: NewKnownScope(principal, TokenProjects{Named: []string{"INFRA"}}), Expiry: &expiry}, unknown)
				if err := writer.write(writer.sessionID); err != nil {
					t.Fatalf("%s: %v", writer.name, err)
				}
				kv, _ := known.watch().Handle()
				stored, err := kv.ReadFromLeader(ctx, writer.sessionID)
				if err != nil {
					t.Fatalf("read the record after %s: %v", writer.name, err)
				}
				if stored.Revision == before || kvchunk.IsManifest(stored.Value) != layout.chunked {
					t.Fatalf("UNKNOWN: after %s the record is at revision %d (was %d), in chunks %t; want a write of a record in chunks %t",
						writer.name, stored.Revision, before, kvchunk.IsManifest(stored.Value), layout.chunked)
				}
				value, _, _, err := kvchunk.Read(ctx, kv, writer.sessionID, stored.Value, stored.Revision)
				if err != nil {
					t.Fatalf("read the record whole after %s: %v", writer.name, err)
				}
				var kept struct {
					Expiry KnownExpiry     `json:"expiry"`
					Newer  json.RawMessage `json:"of_a_newer_build"`
				}
				if err := json.Unmarshal(value, &kept); err != nil {
					t.Fatalf("decode the record after %s: %v", writer.name, err)
				}
				if !reflect.DeepEqual(kept.Expiry, expiry) {
					t.Errorf("%s left the walk's evidence %+v, want %+v", writer.name, kept.Expiry, expiry)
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
	if err := known.RecordWithin(ctx, changed, nil); err != nil {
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
	if err := known.RecordWithin(ctx, changed, nil); err != nil {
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
			return known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Topics: append(slices.Clone(topics), added)}, nil)
		}},
		{"a clean stop's touch", false, "", func(_ *testing.T, ctx context.Context, known *KnownSessions) error {
			return known.TouchWithin(ctx, sessionID, nil)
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
	expiry, err := known.ReadExpiry(testwait.Context(t), sessionID)
	if err != nil || expiry.OldestOwed(stream, 1) != 7 {
		t.Errorf("the record in chunks answers %+v, %v, want the owed message 7", expiry, err)
	}
	if expiry, err := known.ReadExpiry(testwait.Context(t), damaged); !errors.Is(err, kvchunk.ErrDamaged) {
		t.Errorf("the record with a lost chunk answers %+v, %v, want kvchunk.ErrDamaged", expiry, err)
	}
	if expiry, err := known.ReadExpiry(testwait.Context(t), "ses_owed_no_record"); err != nil || expiry != nil {
		t.Errorf("a session with no record answers %+v, %v, want nothing", expiry, err)
	}
	var unopened *KnownSessions
	if _, err := unopened.ReadExpiry(testwait.Context(t), sessionID); !errors.Is(err, ErrKnownSessionsUnavailable) {
		t.Errorf("a store that is not open answers %v, want ErrKnownSessionsUnavailable", err)
	}
}
