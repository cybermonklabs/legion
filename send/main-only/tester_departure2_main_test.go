package session

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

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
			if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Title: title, Capabilities: []string{"aside"}, Topics: tc.row}, nil); err != nil {
				t.Fatalf("the interest change: %v", err)
			}
			after, err := known.watch().KV().Get(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			regErr := known.RecordRegistrationWithin(ctx, admission, KnownSession{SessionID: sessionID, Title: title, Capabilities: []string{"aside"}, Topics: []string{topicT}, Principal: principal, Scope: NewKnownScope(principal, []string{"PUB"})}, nil)
			stored := testerStoredMain(t, known, sessionID)
			t.Logf("OBSERVE %s: the first record %s (revision %d); after the interest change revision %d; the held registration answered %v; T landed %t (topics %#v)",
				tc.name, raw.Value(), raw.Revision(), after.Revision(), regErr, slices.Contains(stored.Topics, topicT), stored.Topics)
			if tc.assertFence && (slices.Contains(stored.Topics, topicT) || !errors.Is(regErr, ErrRecordWrittenSince)) {
				t.Errorf("control: over a record holding a topic the change with no row left the held registration answering %v and topics %v; want %v and no %s", regErr, stored.Topics, ErrRecordWrittenSince, topicT)
			}
		})
	}
}

func testerStoredMain(t *testing.T, known *KnownSessions, sessionID string) KnownSession {
	t.Helper()
	entry, err := known.watch().KV().Get(sessionID)
	if err != nil {
		t.Fatalf("read %s's record: %v", sessionID, err)
	}
	var record KnownSession
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		t.Fatalf("decode %s's record: %v", sessionID, err)
	}
	return record
}
