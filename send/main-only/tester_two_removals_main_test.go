package session

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The reviewer's two-removal order at #12513's c9e37145, in the store: inside the refresh age, a
// registration whose record holds only the agent subject; a second admission of the same
// registration (its write held); the interest change of an unsubscribe of the agent subject, so the
// row holds only T; the held write, which must meet a new revision; the retry's admission (held
// again); then the interest change of a delete of every interest, so there is no row; then the retry's
// write. The retry must answer ErrRecordWrittenSince and T must not land. Control: no delete, where
// the retry lands T.
func TestTesterAttackTwoRemovalsDoNotLetAHeldRegistrationRestoreADeletedTopic(t *testing.T) {
	t.Parallel()
	const agent, topicT = "notifications.agent.ses_tester_two_removals", "notifications.team.tester-two-removals-t"
	const principal, title = "person:ada@example.com", "tester two removals"
	for _, deleted := range []bool{true, false} {
		name := "unsubscribe_then_delete"
		if !deleted {
			name = "control_unsubscribe_and_no_delete"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clock := time.Now()
			known := openKnown(t, func() time.Time { return clock })
			ctx := testwait.Context(t)
			const sessionID = "ses_tester_two_removals"
			registration := func(topics ...string) KnownSession {
				return KnownSession{SessionID: sessionID, Title: title, Capabilities: []string{"aside"}, Topics: topics, Principal: principal, Scope: NewKnownScope(principal, []string{"PUB"})}
			}
			first, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := known.RecordRegistrationWithin(ctx, first, registration(agent), nil); err != nil {
				t.Fatalf("record the first registration: %v", err)
			}
			testwait.Eventually(t, "the copy of the first registration", func() bool {
				_, found := known.Get(sessionID)
				return found
			})
			held, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Title: title, Capabilities: []string{"aside"}, Topics: []string{topicT}}, nil); err != nil {
				t.Fatalf("the unsubscribe's interest change: %v", err)
			}
			afterUnsubscribe := testerStoredMain(t, known, sessionID)
			heldErr := known.RecordRegistrationWithin(ctx, held, registration(agent, topicT), nil)
			t.Logf("OBSERVE %s: after the unsubscribe the record's topics %#v; the first held write answered %v", name, afterUnsubscribe.Topics, heldErr)
			testwait.Eventually(t, "the copy of the record after the unsubscribe", func() bool {
				copied, found := known.Get(sessionID)
				return found && slices.Equal(copied.Topics, afterUnsubscribe.Topics)
			})
			retry, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if deleted {
				if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Title: title, Capabilities: []string{"aside"}}, nil); err != nil {
					t.Fatalf("the delete's interest change: %v", err)
				}
			}
			retryErr := known.RecordRegistrationWithin(ctx, retry, registration(agent, topicT), nil)
			stored := testerStoredMain(t, known, sessionID)
			t.Logf("OBSERVE %s: the retry's held write answered %v; the record's topics %#v", name, retryErr, stored.Topics)
			switch {
			case deleted && (slices.Contains(stored.Topics, topicT) || !errors.Is(retryErr, ErrRecordWrittenSince)):
				t.Errorf("after the unsubscribe and the delete the retry's held write answered %v and the record follows %v; want %v and no %s", retryErr, stored.Topics, ErrRecordWrittenSince, topicT)
			case !deleted && (retryErr != nil || !slices.Contains(stored.Topics, topicT)):
				t.Errorf("control: with no delete the retry's write answered %v and the record follows %v; want it to land %s", retryErr, stored.Topics, topicT)
			}
		})
	}
}

// The deep review's order (A) at #12513's 7c891f37, in the store: inside the refresh age, a
// registration whose record holds [G, A] (G the agent subject); a second admission of the same
// registration adding T (its write held); the unsubscribe of A, so the row holds [G, T]; the held
// write (fenced); the retry's admission (held again); the unsubscribe of T, so the row holds [G];
// then the retry's write. T must not land. Control: no second unsubscribe, where the retry lands T.
func TestTesterAttackTwoPartialUnsubscribesDoNotLetAHeldRegistrationRestoreTheSecond(t *testing.T) {
	t.Parallel()
	const agent, topicA, topicT = "notifications.agent.ses_tester_two_partial", "notifications.team.tester-two-partial-a", "notifications.team.tester-two-partial-t"
	const principal, title = "person:ada@example.com", "tester two partial"
	for _, second := range []bool{true, false} {
		name := "unsubscribe_A_then_T"
		if !second {
			name = "control_unsubscribe_A_only"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clock := time.Now()
			known := openKnown(t, func() time.Time { return clock })
			ctx := testwait.Context(t)
			const sessionID = "ses_tester_two_partial"
			registration := func(topics ...string) KnownSession {
				return KnownSession{SessionID: sessionID, Title: title, Capabilities: []string{"aside"}, Topics: topics, Principal: principal, Scope: NewKnownScope(principal, []string{"PUB"})}
			}
			first, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := known.RecordRegistrationWithin(ctx, first, registration(agent, topicA), nil); err != nil {
				t.Fatalf("record the first registration: %v", err)
			}
			waitTopics := func(topics []string) {
				t.Helper()
				testwait.Eventually(t, "the copy of the record", func() bool {
					copied, found := known.Get(sessionID)
					return found && slices.Equal(copied.Topics, topics)
				})
			}
			waitTopics([]string{agent, topicA})
			held, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Title: title, Capabilities: []string{"aside"}, Topics: []string{agent, topicT}}, nil); err != nil {
				t.Fatalf("the unsubscribe of A: %v", err)
			}
			afterA := testerStoredMain(t, known, sessionID)
			heldErr := known.RecordRegistrationWithin(ctx, held, registration(agent, topicA, topicT), nil)
			t.Logf("OBSERVE %s: after the unsubscribe of A the record's topics %#v; the first held write answered %v", name, afterA.Topics, heldErr)
			waitTopics(afterA.Topics)
			retry, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if second {
				if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Title: title, Capabilities: []string{"aside"}, Topics: []string{agent}}, nil); err != nil {
					t.Fatalf("the unsubscribe of T: %v", err)
				}
			}
			retryErr := known.RecordRegistrationWithin(ctx, retry, registration(agent, topicT), nil)
			stored := testerStoredMain(t, known, sessionID)
			t.Logf("OBSERVE %s: the retry's held write answered %v; the record's topics %#v", name, retryErr, stored.Topics)
			switch {
			case second && (slices.Contains(stored.Topics, topicT) || !errors.Is(retryErr, ErrRecordWrittenSince)):
				t.Errorf("after the unsubscribes of A and T the retry's held write answered %v and the record follows %v; want %v and no %s", retryErr, stored.Topics, ErrRecordWrittenSince, topicT)
			case !second && (retryErr != nil || !slices.Contains(stored.Topics, topicT)):
				t.Errorf("control: with no unsubscribe of T the retry answered %v and the record follows %v; want it to land %s", retryErr, stored.Topics, topicT)
			}
		})
	}
}

// The deep review's order (B) at #12513's 7c891f37, as the state a recreated bucket leaves before the
// watcher notices: this store's copy holds, at the leader's revision R, another record (an earlier
// bucket's revision R, with another title and topic) than the leader holds (the entry's own
// registration with the row's topics). A same-registration admission adding T, the unsubscribe of
// T, then the held write. The row reports whether the interest change writes and whether T lands.
// Control: the copy holds the leader's own record (the skip main shares: T lands).
func TestTesterObserveACopyHoldingAnotherRecordAtTheLeadersRevision(t *testing.T) {
	t.Parallel()
	const kept, other, topicT = "notifications.team.tester-reused-kept", "notifications.team.tester-reused-other", "notifications.team.tester-reused-t"
	const principal, title = "person:ada@example.com", "tester reused revision"
	for _, planted := range []bool{true, false} {
		name := "copy_of_another_record_at_the_same_revision"
		if !planted {
			name = "control_copy_of_the_leaders_record"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clock := time.Now()
			known := openKnown(t, func() time.Time { return clock })
			ctx := testwait.Context(t)
			const sessionID = "ses_tester_reused_revision"
			leader := KnownSession{SessionID: sessionID, Title: title, Capabilities: []string{"aside"}, Topics: []string{kept},
				LastSeen: clock.Add(-time.Minute).UnixMilli(), Principal: principal, PrincipalRecorded: true, Scope: NewKnownScope(principal, []string{"PUB"})}
			value, err := json.Marshal(leader)
			if err != nil {
				t.Fatal(err)
			}
			revision, err := known.watch().KV().Put(sessionID, value)
			if err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the copy of the record", func() bool {
				copied, found := known.Get(sessionID)
				return found && copied.Title == title
			})
			if planted {
				earlier := leader
				earlier.Title, earlier.Topics = "an earlier bucket's record", []string{kept, other}
				watcher := known.watch()
				_, epoch := watcher.Handle()
				known.mu.Lock()
				known.records.Forget(sessionID)
				known.records.Put(watcher, epoch, sessionID, newKnownRow(earlier, kvchunk.Layout{}), revision)
				known.mu.Unlock()
			}
			copied, _ := known.Get(sessionID)
			admission, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Title: title, Capabilities: []string{"aside"}, Topics: []string{kept}}, nil); err != nil {
				t.Fatalf("the unsubscribe's interest change: %v", err)
			}
			head, err := known.watch().KV().Get(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			regErr := known.RecordRegistrationWithin(ctx, admission, KnownSession{SessionID: sessionID, Title: title, Capabilities: []string{"aside"}, Topics: []string{kept, topicT}, Principal: principal, Scope: NewKnownScope(principal, []string{"PUB"})}, nil)
			stored := testerStoredMain(t, known, sessionID)
			t.Logf("OBSERVE %s: the copy held title %q topics %v at revision %d; after the interest change the leader's revision is %d; the held write answered %v; T landed %t", name, copied.Title, copied.Topics, revision, head.Revision(), regErr, slices.Contains(stored.Topics, topicT))
		})
	}
}
