package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnInterestChangeOnlyTakesTopicsOffARecordWithNoScope(t *testing.T) {
	t.Parallel()
	const kept, left, added = "notifications.team.kept", "notifications.team.left", "notifications.team.added"
	const principal = "person:ada@example.com"
	for _, row := range []struct {
		name      string
		stored    KnownSession
		movesTime bool
	}{
		{"a record with no scope", KnownSession{Title: "the record's own", Capabilities: []string{"aside"}, Topics: []string{kept, left}, Principal: principal, PrincipalRecorded: true}, false},
		{"control: a record scoped to PUB", KnownSession{Title: "the record's own", Capabilities: []string{"aside"}, Topics: []string{kept, left}, Principal: principal, PrincipalRecorded: true, Scope: NewKnownScope(principal, TokenProjects{Named: []string{"PUB"}})}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			clock := time.Now()
			known := openKnown(t, func() time.Time { return clock })
			const sessionID = "ses_interest_change_removes"
			before := clock.Add(-time.Hour).UnixMilli()
			stored := row.stored
			stored.SessionID, stored.LastSeen = sessionID, before
			value, err := json.Marshal(stored)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := known.watch().KV().Put(sessionID, value); err != nil {
				t.Fatalf("write the record: %v", err)
			}
			testwait.Eventually(t, "the copy of the record", func() bool {
				held, found := known.Get(sessionID)
				return found && held.LastSeen == stored.LastSeen
			})
			entry := SessionEntry{Title: "the entry's", Capabilities: []string{"entry-cap"}, Projects: []string{"PUB"}, AdmissionToken: "admission-a", BrokerToken: true, UpdatedAt: 1, CredentialAt: 1}
			if err := known.ReconcileTopicsWithin(testwait.Context(t), sessionID, entry, true, func(context.Context) ([]string, bool, error) { return []string{kept, added}, true, nil }, nil, nil); err != nil {
				t.Fatalf("record the interest change: %v", err)
			}
			got, found, err := known.Read(testwait.Context(t), sessionID)
			if err != nil {
				t.Fatalf("read the record after the interest change: %v", err)
			}
			if !found || got.Title != row.stored.Title || !slices.Equal(got.Capabilities, row.stored.Capabilities) || !slices.Equal(got.Topics, []string{kept}) {
				t.Errorf("after the interest change the record reads %+v (found %t); want its own title %q and capabilities %v, with only %s of its topics left",
					got, found, row.stored.Title, row.stored.Capabilities, kept)
			}
			switch {
			case row.movesTime && got.LastSeen != clock.UnixMilli():
				t.Errorf("control: an interest change on a record whose scope covers its registration left last_seen at %d; want the clock's %d", got.LastSeen, clock.UnixMilli())
			case !row.movesTime && got.LastSeen != before:
				t.Errorf("an interest change on a record with no scope moved its last_seen from %d to %d; want it kept, since such a write only takes topics off", before, got.LastSeen)
			}
		})
	}
}

// TestARecordTakesBackTheTopicsThatItAllows: a topic was taken out of a session's row and stored there
// again, and the session's record lacks it. The record's completion asks, for the record that it read,
// which of those topics the record may name, and never whether the session's entry names them: here there
// is none. The record takes back the topics of the answer that the row holds, and no other topic of the
// row. Where another registration writes the record first, the completion asks again for that one.
func TestARecordTakesBackTheTopicsThatItAllows(t *testing.T) {
	t.Parallel()
	const kept, returned, added = "notifications.team.kept", "notifications.team.returned", "notifications.team.added"
	const principal = "person:ada@example.com"
	both := []string{kept, returned}
	pub, infra := []string{"PUB"}, []string{"INFRA"}
	for _, row := range []struct {
		name            string
		projects, later []string
		unscoped        bool
		row, want       []string
		asked           [][]string
	}{
		{name: "a record whose projects allow the topic", projects: pub, row: both, want: both, asked: [][]string{pub}},
		{name: "a record whose projects do not", projects: infra, row: both, want: []string{kept}, asked: [][]string{infra}},
		{name: "a record with no scope", unscoped: true, row: both, want: []string{kept}, asked: [][]string{nil}},
		{name: "a row that lost the topic again", projects: pub, row: []string{kept}, want: []string{kept}, asked: [][]string{pub}},
		{name: "a row with a topic that was not stored again", projects: pub, row: []string{kept, added, returned}, want: both, asked: [][]string{pub}},
		{name: "a registration whose projects do not allow it writes the record first", projects: pub, later: infra, row: both, want: []string{kept}, asked: [][]string{pub, infra}},
		{name: "a registration whose projects allow it writes the record first", projects: infra, later: pub, row: both, want: both, asked: [][]string{infra, pub}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			known, ctx := openKnown(t, stillNow()), testwait.Context(t)
			const sessionID = "ses_topics_stored_again"
			put := func(projects []string) {
				t.Helper()
				record := KnownSession{SessionID: sessionID, Topics: []string{kept}, LastSeen: known.now().UnixMilli(), Principal: principal, PrincipalRecorded: true}
				if !row.unscoped {
					record.Scope = NewKnownScope(principal, TokenProjects{Named: projects})
				}
				value, err := json.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := known.watch().KV().Put(sessionID, value); err != nil {
					t.Fatalf("write the record: %v", err)
				}
				if held := storedRecord(t, known, sessionID); held.ScopeRecorded() == row.unscoped {
					t.Fatalf("the record holds a scope: %t, want %t", held.ScopeRecorded(), !row.unscoped)
				}
			}
			put(row.projects)
			var asked [][]string
			rowTopics := func(context.Context) ([]string, bool, error) {
				if row.later != nil && len(asked) == 0 {
					put(row.later)
				}
				return row.row, true, nil
			}
			allowed := func(record KnownSession) []string {
				asked = append(asked, record.ScopeProjects())
				if slices.Contains(record.ScopeProjects(), "PUB") {
					return []string{returned}
				}
				return nil
			}
			if err := known.ReconcileTopicsWithin(ctx, sessionID, SessionEntry{}, true, rowTopics, nil, &RestoredTopics{Allowed: allowed}); err != nil {
				t.Fatalf("complete the record after the topic was stored again: %v", err)
			}
			if got := storedRecord(t, known, sessionID).Topics; !slices.Equal(got, row.want) {
				t.Errorf("the record holds topics %v, want %v", got, row.want)
			}
			if !slices.EqualFunc(asked, row.asked, slices.Equal) {
				t.Errorf("the completion asked for records of the projects %v, want %v", asked, row.asked)
			}
		})
	}
}

// TestATopicThatComesBackKeepsTheStartThatItHad: the record names a topic with the point from which the
// session follows it. The topic was taken out of the session's row and stored there again, and another
// write of the record has left it out in between, which drops that point. The record names the topic
// again from the same point, so the session is owed no message from before it. A point that the record
// holds by then stands, as does a stream that was made again.
func TestATopicThatComesBackKeepsTheStartThatItHad(t *testing.T) {
	t.Parallel()
	const stream, kept, returned = "stream-a", "notifications.team.kept", "notifications.team.returned"
	const sessionID, principal = "ses_topic_comes_back", "person:ada@example.com"
	both := []string{kept, returned}
	for _, row := range []struct {
		name           string
		streamID       string
		registers      [][]string
		without, taken bool
		want           []ExpiryFollow
	}{
		{name: "the record was completed without it", without: true, want: []ExpiryFollow{{Topic: returned, AfterSequence: 41}}},
		{name: "a registration recorded itself without it", streamID: stream, registers: [][]string{{kept}}, want: []ExpiryFollow{{Topic: returned, AfterSequence: 41}}},
		{name: "a registration follows it from a later point", streamID: stream, registers: [][]string{{kept}, both}, want: []ExpiryFollow{{Topic: returned, AfterSequence: 90}}},
		{name: "a registration on a stream that was made again", streamID: "stream-b", registers: [][]string{{kept}}},
		{name: "the row lost it again", without: true, taken: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			known, ctx := openKnown(t, stillNow()), testwait.Context(t)
			registerAfter := func(streamID string, sequence uint64, topics []string) {
				t.Helper()
				if err := register(t, known, KnownSession{SessionID: sessionID, Topics: topics, Principal: principal, Expiry: &KnownExpiry{StreamID: streamID, RegisteredAfter: sequence}}); err != nil {
					t.Fatalf("register with the topics %v: %v", topics, err)
				}
			}
			reconcile := func(topics []string, restored *RestoredTopics) {
				t.Helper()
				if err := known.ReconcileTopicsWithin(ctx, sessionID, SessionEntry{}, true, func(context.Context) ([]string, bool, error) { return topics, true, nil }, nil, restored); err != nil {
					t.Fatalf("complete the record from a row with %v: %v", topics, err)
				}
			}
			registerAfter(stream, 5, []string{kept})
			registerAfter(stream, 41, both)
			before := storedRecord(t, known, sessionID).Expiry
			if want := []ExpiryFollow{{Topic: returned, AfterSequence: 41}}; before == nil || !slices.Equal(before.Follows, want) {
				t.Fatalf("UNKNOWN: the record holds the evidence %+v before the topic is taken out, want the points %+v", before, want)
			}

			if row.without {
				reconcile([]string{kept}, nil)
			}
			for _, topics := range row.registers {
				registerAfter(row.streamID, 90, topics)
			}
			rowTopics := both
			if row.taken {
				rowTopics = []string{kept}
			}
			reconcile(rowTopics, &RestoredTopics{Allowed: func(KnownSession) []string { return []string{returned} }, Followed: before})

			record := storedRecord(t, known, sessionID)
			if !slices.Equal(record.Topics, rowTopics) || !slices.Equal(record.Expiry.Follows, row.want) {
				t.Errorf("the record holds topics %v from the points %+v, want %v from %+v", record.Topics, record.Expiry.Follows, rowTopics, row.want)
			}
		})
	}
}

// TestADamagedRecordTakesNoTopicBack: a chunk of the record is gone, and this store still holds its copy
// of it whole. The write that replaces the damaged record names the topics that the copy held, and no
// topic that was stored again.
func TestADamagedRecordTakesNoTopicBack(t *testing.T) {
	t.Parallel()
	const sessionID, returned = "ses_topics_stored_again_damaged", "notifications.team.returned"
	const principal = "person:ada@example.com"
	topics, ctx := kvchunktest.Topics("damaged", 400), testwait.Context(t)
	conn := kvchunktest.SmallPayloadNATS(t)
	known := openKnownOn(t, conn, stillNow())
	if err := seedRecord(ctx, known, KnownSession{SessionID: sessionID, Topics: topics, Principal: principal, PrincipalRecorded: true, Scope: NewKnownScope(principal, TokenProjects{Named: []string{"PUB"}})}); err != nil {
		t.Fatalf("record the record: %v", err)
	}
	requireKnownTopics(t, "the store that wrote the record", known, sessionID, topics)
	kv := rawKnown(t, conn)
	chunks := kvchunktest.LiveChunkKeys(t, kv)
	if err := kv.Delete(chunks[len(chunks)/2]); err != nil {
		t.Fatalf("delete a chunk: %v", err)
	}
	rowTopics := append(slices.Clone(topics), returned)
	if err := known.ReconcileTopicsWithin(ctx, sessionID, SessionEntry{}, true, func(context.Context) ([]string, bool, error) { return rowTopics, true, nil }, nil, &RestoredTopics{Allowed: func(KnownSession) []string {
		t.Error("the completion asked which topics a damaged record may name")
		return []string{returned}
	}}); err != nil {
		t.Fatalf("complete the record: %v", err)
	}
	requireKnownTopics(t, "a store that read the bucket afresh", openKnownOn(t, conn, stillNow()), sessionID, topics)
}

func TestAnUnsubscribeWhileARegistrationsWriteIsHeldBringsNoRecordPastTheRetentionBack(t *testing.T) {
	t.Parallel()
	const kept, left = "notifications.team.kept", "notifications.team.left"
	const earlier, later = "person:ada@example.com", "person:grace@example.com"
	for _, row := range []struct {
		name       string
		age        time.Duration
		expired    bool
		registrant string
	}{
		{"a record past the retention, the registration as another principal", KnownSessionRetention + time.Hour, true, later},
		{"a record past the retention, the registration as the same principal", KnownSessionRetention + time.Hour, true, earlier},
		{"control: a record inside the retention", time.Hour, false, later},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			clock := time.Now()
			known := openKnown(t, func() time.Time { return clock })
			ctx := testwait.Context(t)
			const sessionID = "ses_unsubscribe_over_an_aged_record"
			old := KnownSession{SessionID: sessionID, Title: "the earlier registration's", Capabilities: []string{"aside"}, Topics: []string{kept, left},
				LastSeen: clock.Add(-row.age).UnixMilli(), Principal: earlier, PrincipalRecorded: true, Scope: NewKnownScope(earlier, TokenProjects{Named: []string{"PUB"}})}
			value, err := json.Marshal(old)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := known.watch().KV().Put(sessionID, value); err != nil {
				t.Fatalf("write the earlier registration's record: %v", err)
			}
			admission, err := known.AdmitRegistration(ctx, sessionID, row.registrant, nil, nil)
			if err != nil {
				t.Fatalf("admit the later registration: %v", err)
			}
			if err := known.ReconcileTopicsWithin(ctx, sessionID, registrationNaming("PUB"), true, func(context.Context) ([]string, bool, error) { return []string{kept}, true, nil }, nil, nil); err != nil {
				t.Fatalf("record the unsubscribe: %v", err)
			}
			got, found, err := known.Read(ctx, sessionID)
			if err != nil {
				t.Fatalf("read the record after the unsubscribe: %v", err)
			}
			switch {
			case row.expired && found:
				t.Errorf("an unsubscribe while the later registration's write was held brought the record past the retention back: %+v; want no record", got)
			case !row.expired && (!found || got.Title != old.Title || !slices.Equal(got.Topics, []string{kept})):
				t.Errorf("control: after the unsubscribe the record reads %+v (found %t); want its own title %q with only %s of its topics left", got, found, old.Title, kept)
			}
			registered := KnownSession{SessionID: sessionID, Title: "the later registration's", Capabilities: []string{"steer"}, Topics: []string{kept, left}, Principal: row.registrant, Scope: NewKnownScope(row.registrant, TokenProjects{Named: []string{"PUB"}})}
			if err := known.RecordRegistrationWithin(ctx, admission, registered, nil); !errors.Is(err, ErrRecordWrittenSince) {
				t.Errorf("the later registration's write, held until after the unsubscribe, answered %v; want %v, so that registration sends again", err, ErrRecordWrittenSince)
			}
			if stored := storedRecord(t, known, sessionID); slices.Contains(stored.Topics, left) {
				t.Errorf("the stored record follows %s, which the session unsubscribed while its registration's write was held: %+v", left, stored)
			}
		})
	}
}

func TestAnUnsubscribeOfATopicTheRecordLacksStillFencesARegistrationWriteHeldBehindIt(t *testing.T) {
	t.Parallel()
	const kept, unsubscribed = "notifications.team.kept", "notifications.team.unsubscribed"
	const principal = "person:ada@example.com"
	for _, row := range []struct {
		name      string
		age       time.Duration
		scope     *KnownScope
		movesTime bool
	}{
		{"a record past the retention", KnownSessionRetention + time.Hour, NewKnownScope(principal, TokenProjects{Named: []string{"PUB"}}), false},
		{"a record with no scope", time.Hour, nil, false},
		{"a record with no scope written inside the refresh age", time.Minute, nil, false},
		{"a record whose scope does not cover the registration", time.Hour, NewKnownScope(principal, TokenProjects{Named: []string{"PRIV"}}), false},
		{"control: a record whose scope covers the registration", time.Hour, NewKnownScope(principal, TokenProjects{Named: []string{"PUB"}}), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			clock := time.Now()
			known := openKnown(t, func() time.Time { return clock })
			ctx := testwait.Context(t)
			const sessionID = "ses_unsubscribe_of_a_topic_the_record_lacks"
			old := KnownSession{SessionID: sessionID, Title: "the earlier registration's", Capabilities: []string{"aside"}, Topics: []string{kept},
				LastSeen: clock.Add(-row.age).UnixMilli(), Principal: principal, PrincipalRecorded: true, Scope: row.scope}
			value, err := json.Marshal(old)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := known.watch().KV().Put(sessionID, value); err != nil {
				t.Fatalf("write the earlier registration's record: %v", err)
			}
			admission, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
			if err != nil {
				t.Fatalf("admit the registration: %v", err)
			}
			if err := known.ReconcileTopicsWithin(ctx, sessionID, registrationNaming("PUB"), true, func(context.Context) ([]string, bool, error) { return []string{kept}, true, nil }, nil, nil); err != nil {
				t.Fatalf("record the unsubscribe of %s: %v", unsubscribed, err)
			}
			wantSeen := old.LastSeen
			if row.movesTime {
				wantSeen = clock.UnixMilli()
			}
			if after := storedRecord(t, known, sessionID); after.LastSeen != wantSeen || after.Title != old.Title || !slices.Equal(after.Topics, old.Topics) {
				t.Errorf("the unsubscribe changed the record to %+v; want its fields kept and last_seen %d", after, wantSeen)
			}
			registered := KnownSession{SessionID: sessionID, Title: "the later registration's", Capabilities: []string{"steer"}, Topics: []string{kept, unsubscribed}, Principal: principal, Scope: NewKnownScope(principal, TokenProjects{Named: []string{"PUB"}})}
			if err := known.RecordRegistrationWithin(ctx, admission, registered, nil); !errors.Is(err, ErrRecordWrittenSince) {
				t.Errorf("the registration's write, held until after the unsubscribe, answered %v; want %v, so that registration sends again", err, ErrRecordWrittenSince)
			}
			if stored := storedRecord(t, known, sessionID); slices.Contains(stored.Topics, unsubscribed) {
				t.Errorf("the stored record follows %s, which the session unsubscribed while its registration's write was held: %+v", unsubscribed, stored)
			}
		})
	}
}

func TestAnInterestChangeOverADamagedRecordOfARegistrationWithNoCredentialKeepsItsOwnScope(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_known_damaged_no_credential"
	topics := kvchunktest.Topics("uncredentialed", 400)
	entry := SessionEntry{Title: "the PUB registration's", Capabilities: []string{"steer"}, Projects: []string{"PUB"}, AdmissionToken: "admission-pub", BrokerToken: true, UpdatedAt: 1, CredentialAt: 1}
	for _, row := range []struct {
		name    string
		damaged bool
	}{
		{"a chunked record missing a chunk", true},
		{"control: the chunked record whole", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn := kvchunktest.SmallPayloadNATS(t)
			known := openKnownOn(t, conn, stillNow())
			ctx := testwait.Context(t)
			if err := register(t, known, KnownSession{SessionID: sessionID, Title: "the registration with no credential", Topics: topics}); err != nil {
				t.Fatalf("record the registration: %v", err)
			}
			if head, _, err := known.Read(ctx, sessionID); err != nil || !head.PrincipalRecorded || head.Principal != "" {
				t.Fatalf("the registration's record names %q, recorded %t (%v); the row needs no principal, recorded", head.Principal, head.PrincipalRecorded, err)
			}
			if row.damaged {
				kv := rawKnown(t, conn)
				chunks := kvchunktest.LiveChunkKeys(t, kv)
				if err := kv.Delete(chunks[len(chunks)/2]); err != nil {
					t.Fatalf("delete a chunk: %v", err)
				}
			}
			if err := known.ReconcileTopicsWithin(ctx, sessionID, entry, true, func(context.Context) ([]string, bool, error) { return topics[:len(topics)-1], true, nil }, nil, nil); err != nil {
				t.Fatalf("record the interest change: %v", err)
			}
			record, found, err := known.Read(ctx, sessionID)
			if err != nil || !found {
				t.Fatalf("Read after the interest change = %t, %v; want the record", found, err)
			}
			if len(record.ScopeProjects()) != 0 || !record.ScopeRecorded() {
				t.Errorf("the record holds the scope %v, recorded %t; want the head's own, recorded with no project", record.ScopeProjects(), record.ScopeRecorded())
			}
			if extra := slices.DeleteFunc(slices.Clone(record.Topics), func(topic string) bool { return slices.Contains(topics, topic) }); len(extra) > 0 {
				t.Errorf("the record holds %v, which the head did not; want no topic the head lacked", extra)
			}
			if !record.PrincipalRecorded || record.Principal != "" {
				t.Errorf("the record names %q, recorded %t; want the registration's none, recorded", record.Principal, record.PrincipalRecorded)
			}
		})
	}
}

func knownStreamLastSeq(t *testing.T, conn *nats.Conn) uint64 {
	t.Helper()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo("KV_" + bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("read the known-session stream: %v", err)
	}
	return info.State.LastSeq
}

func TestAPrincipalClearOverAForgedHeadDeletesNoChunkItsManifestNames(t *testing.T) {
	t.Parallel()
	const sessionID, generation = "ses_clear_forged_head", "VICTIMCHUNKVICTIMCHUNKVICT"
	conn := kvchunktest.SmallPayloadNATS(t)
	known := openKnownOn(t, conn, stillNow())
	ctx := testwait.Context(t)
	if err := register(t, known, KnownSession{SessionID: sessionID, Title: "the earlier principal's", Topics: []string{"notifications.team.forged"}, Principal: "person:mallory@example.com"}); err != nil {
		t.Fatalf("record the earlier principal's registration: %v", err)
	}
	kv := rawKnown(t, conn)
	whole, err := kv.Get(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	orphan := kvchunk.Prefix + generation + ".0"
	if _, err := kv.Put(orphan, []byte("a chunk no record of this session wrote")); err != nil {
		t.Fatalf("plant the orphan chunk: %v", err)
	}
	head := []byte(`{"chunked":{"generation":"` + generation + `","chunks":50,"bytes":4096,"sha256":"` + strings.Repeat("0", 64) + `"},` + string(whole.Value()[1:]))
	if _, err := kv.Put(sessionID, head); err != nil {
		t.Fatalf("store the forged head: %v", err)
	}
	before := knownStreamLastSeq(t, conn)
	if _, err := known.AdmitRegistration(ctx, sessionID, "person:ada@example.com", nil, nil); err != nil {
		t.Fatalf("admit another principal's registration: %v", err)
	}
	if sent := knownStreamLastSeq(t, conn) - before; sent != 1 {
		t.Errorf("the principal clear stored %d messages; want its one write of the head and no delete of a chunk the forged manifest names", sent)
	}
	if _, err := kv.Get(orphan); err != nil {
		t.Errorf("after the principal clear the chunk under the forged generation reads %v; want it standing", err)
	}
}

func TestAReconcileOverADamagedHeadKeepsNoTopicWithoutACopyOfItsGeneration(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_reconcile_damaged_unverified"
	topics := kvchunktest.Topics("unverified", 400)
	conn := kvchunktest.SmallPayloadNATS(t)
	ctx := testwait.Context(t)
	if err := register(t, openKnownOn(t, conn, stillNow()), KnownSession{SessionID: sessionID, Title: "the PUB registration's", Topics: topics, Principal: "person:ada@example.com", Scope: NewKnownScope("person:ada@example.com", TokenProjects{Named: []string{"PUB"}})}); err != nil {
		t.Fatalf("record the registration: %v", err)
	}
	kv := rawKnown(t, conn)
	head, err := kv.Get(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	var view struct {
		Topics []string `json:"topics"`
	}
	if err := json.Unmarshal(head.Value(), &view); err != nil || len(view.Topics) == 0 {
		t.Fatalf("setup: the head's view holds %v (%v); want the topics its manifest shows", view.Topics, err)
	}
	chunks := kvchunktest.LiveChunkKeys(t, kv)
	if err := kv.Delete(chunks[len(chunks)/2]); err != nil {
		t.Fatalf("delete a chunk: %v", err)
	}
	known := openKnownOn(t, conn, stillNow())
	if err := known.ReconcileTopicsWithin(ctx, sessionID, SessionEntry{}, false, func(context.Context) ([]string, bool, error) {
		return append(slices.Clone(topics), view.Topics...), true, nil
	}, nil, nil); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	record := storedRecord(t, known, sessionID)
	if len(record.Topics) != 0 {
		t.Errorf("the reconcile over a damaged head this store holds no copy of wrote %d topics; want none, since a manifest's view is no registration's evidence", len(record.Topics))
	}
	if record.Principal != "person:ada@example.com" || !record.ScopeRecorded() || !slices.Equal(record.ScopeProjects(), []string{"PUB"}) {
		t.Errorf("the reconcile wrote %+v; want the head's own principal and scope", record)
	}
}

func TestAReconcileWritesNothingOverARecordOfABucketCreatedAgainSinceItsRead(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_reconcile_recreated"
	const kept, otherTopic = "notifications.team.recreated-kept", "notifications.team.recreated-other"
	conn := kvchunktest.SmallPayloadNATS(t)
	known := openKnownOn(t, conn, stillNow())
	ctx := testwait.Context(t)
	if err := register(t, known, KnownSession{SessionID: sessionID, Topics: []string{kept, "notifications.team.recreated-left"}, Principal: "person:ada@example.com", KeyThumbprint: "key-ada"}); err != nil {
		t.Fatalf("record the first registration: %v", err)
	}
	recreated := false
	err := known.ReconcileTopicsWithin(ctx, sessionID, SessionEntry{}, false, func(context.Context) ([]string, bool, error) {
		if !recreated {
			recreated = true
			js, err := conn.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			if err := js.DeleteKeyValue(bus.KnownSessionBucket); err != nil {
				t.Fatalf("delete the known-session bucket: %v", err)
			}
			if err := register(t, openKnownOn(t, conn, stillNow()), KnownSession{SessionID: sessionID, Topics: []string{otherTopic}, Principal: "person:grace@example.com", KeyThumbprint: "key-grace"}); err != nil {
				t.Fatalf("record another principal's registration in the bucket created again: %v", err)
			}
		}
		return []string{kept, otherTopic}, true, nil
	}, nil, nil)
	t.Logf("the reconcile answered %v", err)
	stored, err := rawKnown(t, conn).Get(sessionID)
	if err != nil {
		t.Fatalf("read the record from the bucket created again: %v", err)
	}
	var record KnownSession
	if err := json.Unmarshal(stored.Value(), &record); err != nil {
		t.Fatal(err)
	}
	if record.Principal != "person:grace@example.com" || record.KeyThumbprint != "key-grace" || slices.Contains(record.Topics, kept) {
		t.Errorf("the bucket created again holds %+v; want the later registration's principal, key and topics, nothing of the record the reconcile read before the bucket was created again", record)
	}
}

func TestADamagedPrincipalClearRetainsTopicsOnlyFromAVerifiedFullCopy(t *testing.T) {
	t.Parallel()
	const (
		sessionID          = "ses_clear_damaged_evidence"
		prior, next        = "person:ada@example.com", "person:grace@example.com"
		key, proofHash     = "prior-key", "prior-proof-hash"
		synthesizedTopic   = "notifications.team.f.>"
		extensionField     = "newer_build_field"
		extensionFieldJSON = `{"kept":"from-verified-copy"}`
	)
	wide := []string{"notifications.team.f.*.a", "notifications.team.f.b.*"}
	for i := range 300 {
		wide = append(wide, fmt.Sprintf("notifications.team.f.z%04d-%s", i, strings.Repeat("x", 270)))
	}
	for _, row := range []struct {
		name       string
		copyState  string
		wantTopics bool
	}{
		{"no verified full copy", "none", false},
		{"copy of another chunk generation at the same revision", "wrong_generation", false},
		{"copy at an older record revision", "wrong_revision", false},
		{"copy whose bucket incarnation epoch does not match", "wrong_epoch", false},
		{"control: verified full copy matching revision, epoch and generation", "verified", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn := kvchunktest.SmallPayloadNATS(t)
			ctx := testwait.Context(t)
			seeder := openKnownOn(t, conn, stillNow())
			kv := rawKnown(t, conn)
			if _, err := kv.Put(sessionID, []byte(fmt.Sprintf(`{"session_id":%q,"last_seen":%d,%q:%s}`, sessionID, time.Now().UnixMilli(), extensionField, extensionFieldJSON))); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "seeder cache to hold newer-build field", func() bool {
				_, unknown, _, ok := seeder.cachedAt(sessionID, 0)
				return ok && string(unknown[extensionField]) == extensionFieldJSON
			})
			if err := register(t, seeder, KnownSession{
				SessionID: sessionID, Title: "prior title", Capabilities: []string{"steer"},
				Topics: wide, Principal: prior, KeyThumbprint: key, ProofHash: proofHash,
				Scope: NewKnownScope(prior, TokenProjects{Named: []string{"PUB"}}),
			}); err != nil {
				t.Fatalf("seed wide chunked record: %v", err)
			}
			if err := seeder.UpdateExpiry(ctx, sessionID, func(record *KnownSession, _ uint64) error {
				record.Expiry = &KnownExpiry{StreamID: "stream-a", Owed: []ExpiryCandidate{{StreamID: "stream-a", Sequence: 57, AccessFacts: ExpiryAccessFacts{Projects: []string{"PUB"}}}}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			head, err := kv.Get(sessionID)
			if err != nil || !kvchunk.IsManifest(head.Value()) {
				t.Fatalf("expected real chunk manifest, got %v", err)
			}
			var original KnownSession
			if err := json.Unmarshal(head.Value(), &original); err != nil || !slices.Contains(original.Topics, synthesizedTopic) {
				t.Fatalf("the real manifest did not synthesize the wildcard: topics %v, error %v", original.Topics, err)
			}
			chunks := kvchunktest.LiveChunkKeys(t, kv)
			if len(chunks) < 2 {
				t.Fatalf("expected at least 2 live chunks, got %d", len(chunks))
			}
			var clearing *KnownSessions
			switch row.copyState {
			case "none":
				if err := kv.Delete(chunks[len(chunks)/2]); err != nil {
					t.Fatal(err)
				}
				clearing = openKnownOn(t, conn, stillNow())
			case "wrong_generation", "wrong_revision", "wrong_epoch":
				clearing = openKnownOn(t, conn, stillNow())
				requireKnownTopics(t, "clearing copy before mutation", clearing, sessionID, wide)
				if err := kv.Delete(chunks[len(chunks)/2]); err != nil {
					t.Fatal(err)
				}
				held, _ := clearing.cached(sessionID)
				layout := held.stored()
				if row.copyState == "wrong_generation" {
					layout.Generation += "-other"
				}
				watcher := clearing.watch()
				_, epoch := watcher.Handle()
				clearing.mu.Lock()
				revision := head.Revision()
				switch row.copyState {
				case "wrong_revision":
					clearing.records.Forget(sessionID)
					revision--
				case "wrong_epoch":
					clearing.records.BeginRead(kvwatch.Read{Epoch: epoch + 1, LastSeq: revision})
				}
				outcome := clearing.records.Put(watcher, epoch, sessionID, newKnownRow(held.session(), layout), revision)
				clearing.mu.Unlock()
				if outcome != kvwatch.Applied {
					t.Fatalf("the mismatched full-copy fixture was not installed: %v", outcome)
				}
			case "verified":
				clearing = openKnownOn(t, conn, stillNow())
				requireKnownTopics(t, "verified clearing copy", clearing, sessionID, wide)
				if err := kv.Delete(chunks[len(chunks)/2]); err != nil {
					t.Fatal(err)
				}
				copied := clearing.cachedHeld(clearing.watch(), sessionID)
				manifest, err := kvchunk.ReadLayout(head.Value())
				if err != nil {
					t.Fatal(err)
				}
				if !copied.found || copied.revision != head.Revision() || copied.epoch != clearing.watch().Epoch() || copied.layout.Generation != manifest.Generation {
					t.Fatalf("the control has no matching full evidence before the clear: found %t, revision %d/%d, epoch %d/%d, layout %+v", copied.found, copied.revision, head.Revision(), copied.epoch, clearing.watch().Epoch(), copied.layout)
				}
			}
			remainingChunk := chunks[0]
			if remainingChunk == chunks[len(chunks)/2] {
				remainingChunk = chunks[1]
			}
			if _, err := clearing.AdmitRegistration(ctx, sessionID, next, nil, nil); err != nil {
				t.Fatalf("AdmitRegistration over damaged record: %v", err)
			}
			handle, _ := clearing.watch().Handle()
			afterHead, err := handle.ReadFromLeader(ctx, sessionID)
			if err != nil {
				t.Fatal(err)
			}
			whole, _, _, err := kvchunk.Read(ctx, handle, sessionID, afterHead.Value, afterHead.Revision)
			if err != nil {
				t.Fatalf("read cleared record whole: %v", err)
			}
			var record KnownSession
			if err := json.Unmarshal(whole, &record); err != nil {
				t.Fatal(err)
			}
			if record.Principal != "" || record.PrincipalRecorded || record.Title != "prior title" || !slices.Equal(record.Capabilities, []string{"steer"}) || record.KeyThumbprint != key || record.ProofHash != proofHash || record.LastSeen != original.LastSeen || record.Scope == nil || record.Scope.Principal() != original.Scope.Principal() || !slices.Equal(record.ScopeProjects(), original.ScopeProjects()) || record.ScopeRecorded() {
				t.Errorf("damaged clear lost safe head metadata: %+v", record)
			}
			if slices.Contains(record.Topics, synthesizedTopic) {
				t.Errorf("damaged clear promoted synthesized manifest wildcard %s", synthesizedTopic)
			}
			if row.wantTopics && !slices.Equal(record.Topics, wide) {
				t.Errorf("verified copy control kept %d topics, want %d", len(record.Topics), len(wide))
			}
			if !row.wantTopics && len(record.Topics) != 0 {
				t.Errorf("unverified damaged clear kept %d topics (%v), want 0", len(record.Topics), record.Topics)
			}
			if record.Expiry == nil || !slices.Equal(record.Expiry.Notices, []ExpiryKey{{StreamID: DamagedRecordStream, Sequence: head.Revision()}}) {
				t.Errorf("the damaged clear kept expiry %+v; want one notice under the damaged head's revision %d", record.Expiry, head.Revision())
			}
			if owed := record.Expiry != nil && record.Expiry.Owes(ExpiryKey{StreamID: "stream-a", Sequence: 57}); owed != row.wantTopics {
				t.Errorf("expiry evidence retained=%t; want %t, from the same verified full copy as the topics", owed, row.wantTopics)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(whole, &fields); err != nil {
				t.Fatal(err)
			}
			if got, ok := fields[extensionField]; ok != row.wantTopics || (ok && string(got) != extensionFieldJSON) {
				t.Errorf("newer-build field present=%t val=%s; want present=%t", ok, got, row.wantTopics)
			}
			if !row.wantTopics {
				if _, err := kv.Get(remainingChunk); err != nil {
					t.Errorf("untrusted damaged clear deleted chunk %s instead of keeping cleanup layout empty: %v", remainingChunk, err)
				}
			}
		})
	}
}

func TestARemovalKeepsARecordReadableForTheRetentionFromTheRemoval(t *testing.T) {
	t.Parallel()
	const sessionID, principal = "ses_removal_time", "person:ada@example.com"
	const kept, removed = "notifications.team.time-kept", "notifications.team.time-removed"
	for _, row := range []struct {
		name  string
		scope *KnownScope
		moves bool
	}{
		{"a record whose recorded scope covers the entry", NewKnownScope(principal, TokenProjects{Named: []string{"PUB"}}), true},
		{"control: a record with no scope keeps its time", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			clock := &knownClock{at: start}
			known := openKnown(t, clock.Now)
			ctx := testwait.Context(t)
			record := KnownSession{SessionID: sessionID, Topics: []string{kept, removed}, LastSeen: start.UnixMilli(), Principal: principal, PrincipalRecorded: true, Scope: row.scope}
			value, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := known.watch().KV().Put(sessionID, value); err != nil {
				t.Fatal(err)
			}
			clock.set(start.Add(5 * time.Minute))
			if err := known.ReconcileTopicsWithin(ctx, sessionID, registrationNaming("PUB"), true, func(context.Context) ([]string, bool, error) { return []string{kept}, true, nil }, nil, nil); err != nil {
				t.Fatalf("record the removal: %v", err)
			}
			clock.set(start.Add(KnownSessionRetention + time.Minute))
			_, found, err := known.Read(ctx, sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if found != row.moves {
				t.Errorf("a minute past the retention from the registration, four minutes inside it from the removal, Read found the record %t; want %t", found, row.moves)
			}
		})
	}
}

func TestARegistrationThatChangedTheRowWritesItsRecordWhereItsBytesMatch(t *testing.T) {
	t.Parallel()
	const sessionID, principal = "ses_registration_wrote_row", "person:ada@example.com"
	topics := []string{"notifications.team.readded-g", "notifications.team.readded-t"}
	for _, row := range []struct {
		name     string
		wroteRow bool
		stale    bool
	}{
		{"a registration that re-added the topics a paused reconcile read as gone", true, false},
		{"a registration whose copy holds the record before the reconcile's write", false, true},
		{"control: an unchanged registration inside the refresh age writes nothing", false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			known := openKnown(t, stillNow())
			ctx := testwait.Context(t)
			record := KnownSession{SessionID: sessionID, Title: "the registration's", Topics: topics, Principal: principal, Scope: NewKnownScope(principal, TokenProjects{Named: []string{"PUB"}})}
			if err := register(t, known, record); err != nil {
				t.Fatalf("record the registration: %v", err)
			}
			if row.stale {
				if err := known.ReconcileTopicsWithin(ctx, sessionID, SessionEntry{}, false, func(context.Context) ([]string, bool, error) { return nil, true, nil }, nil, nil); err != nil {
					t.Fatalf("the reconcile after the delete: %v", err)
				}
				watcher := known.watch()
				_, epoch := watcher.Handle()
				revision := storedRevision(t, known, sessionID)
				known.mu.Lock()
				stale := record
				stale.markRegistration()
				stale.LastSeen = stillNow()().UnixMilli()
				known.records.Put(watcher, epoch, sessionID, newKnownRow(stale, kvchunk.Layout{}), revision+1)
				known.mu.Unlock()
				admission, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				if err := known.RecordRegistrationWithin(ctx, admission, record, nil); err != nil {
					t.Fatalf("the registration: %v", err)
				}
				if got := storedRecord(t, known, sessionID); !slices.Equal(got.Topics, topics) {
					t.Errorf("the registration over the emptied record, its copy behind, left %v; want %v", got.Topics, topics)
				}
				return
			}
			registered := storedRevision(t, known, sessionID)
			calls := 0
			err := known.ReconcileTopicsWithin(ctx, sessionID, SessionEntry{}, false, func(context.Context) ([]string, bool, error) {
				calls++
				if calls > 1 {
					return topics, true, nil
				}
				admission, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				if row.wroteRow {
					admission = admission.WroteRow()
				}
				if err := known.RecordRegistrationWithin(ctx, admission, record, nil); err != nil {
					t.Fatalf("the later registration: %v", err)
				}
				if !row.wroteRow {
					if revision := storedRevision(t, known, sessionID); revision != registered {
						t.Errorf("control: an unchanged registration moved the record from revision %d to %d; want no write", registered, revision)
					}
					return topics, true, nil
				}
				return nil, true, nil
			}, nil, nil)
			if err != nil {
				t.Fatalf("the reconcile: %v", err)
			}
			if got := storedRecord(t, known, sessionID); !slices.Equal(got.Topics, topics) {
				t.Errorf("after the later registration re-added %v the record holds %v; want them, since the reconcile's write over the earlier revision must not land", topics, got.Topics)
			}
		})
	}
}

func storedRevision(t *testing.T, known *KnownSessions, sessionID string) uint64 {
	t.Helper()
	entry, err := known.watch().KV().Get(sessionID)
	if err != nil {
		t.Fatalf("read %s's record: %v", sessionID, err)
	}
	return entry.Revision()
}

func TestAnAdminDeleteOverADamagedRecordFencesAFirstRegistrationsHeldWrite(t *testing.T) {
	t.Parallel()
	const principal, sessionID, deleted = "person:ada@example.com", "ses_admin_delete_fence", "notifications.team.deleted"
	for _, row := range []struct {
		name  string
		store func(t *testing.T, conn *nats.Conn, known *KnownSessions)
	}{
		{"a chunked record missing a chunk", func(t *testing.T, conn *nats.Conn, known *KnownSessions) {
			if err := register(t, known, KnownSession{SessionID: sessionID, Principal: principal, Topics: kvchunktest.Topics("damaged", 400), Scope: NewKnownScope(principal, TokenProjects{Named: []string{"PUB"}})}); err != nil {
				t.Fatalf("record the earlier registration: %v", err)
			}
			kv := rawKnown(t, conn)
			chunks := kvchunktest.LiveChunkKeys(t, kv)
			if err := kv.Delete(chunks[len(chunks)/2]); err != nil {
				t.Fatalf("delete a chunk: %v", err)
			}
		}},
		{"control: a record whose scope covers the registration", func(t *testing.T, _ *nats.Conn, known *KnownSessions) {
			if err := register(t, known, KnownSession{SessionID: sessionID, Principal: principal, Topics: []string{deleted}, Scope: NewKnownScope(principal, TokenProjects{Named: []string{"PUB"}})}); err != nil {
				t.Fatalf("record the earlier registration: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn := kvchunktest.SmallPayloadNATS(t)
			known := openKnownOn(t, conn, stillNow())
			ctx := testwait.Context(t)
			row.store(t, conn, known)
			admission, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
			if err != nil {
				t.Fatalf("admit the registration: %v", err)
			}
			entry := SessionEntry{Title: "the first registration's", Projects: []string{"PUB"}, BrokerToken: true, UpdatedAt: 1, CredentialAt: 1}
			if err := known.ReconcileTopicsWithin(ctx, sessionID, SessionEntry{}, false, func(context.Context) ([]string, bool, error) { return nil, true, nil }, nil, nil); err != nil {
				t.Fatalf("record the admin delete of the session's interests: %v", err)
			}
			registered := KnownSession{SessionID: sessionID, Title: entry.Title, Topics: []string{deleted}, Principal: principal, Scope: NewKnownScope(principal, TokenProjects{Named: []string{"PUB"}})}
			if err := known.RecordRegistrationWithin(ctx, admission, registered, nil); !errors.Is(err, ErrRecordWrittenSince) {
				t.Errorf("the registration's write, held until after the admin delete, answered %v; want %v, so that registration sends again", err, ErrRecordWrittenSince)
			}
			if stored := storedRecord(t, known, sessionID); slices.Contains(stored.Topics, deleted) {
				t.Errorf("the stored record follows %s, which an admin delete removed while the registration's write was held: %+v", deleted, stored)
			}
		})
	}
}
