package main

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The reviewer's set 1 item 2 against c4b6c982: a registration's reconcile that cannot judge the row
// answers the retryable 503, never 200. A first registration adds kept and T; its record write is
// held; the session's interests are deleted; the write is let go, and at the next leader read of the
// row (the reconcile's) the row is a value this build cannot decode, or is deleted at the leader, or
// the read fails. Control: the row read as stored, 200.
func TestTesterAttackARegistrationsReconcileThatCannotJudgeTheRowAnswersTheRetryable503(t *testing.T) {
	t.Parallel()
	const kept, topicT = "notifications.team.tester-judge-kept", "notifications.team.tester-judge-t"
	for _, tc := range []string{"undecodable", "deleted_at_the_leader", "read_fails", "control_row_as_stored"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			r := newTesterFenceRig(t)
			s := newCauseSession(t, "judge_"+tc)
			interests := openInterestBucket(t, r.c.url)
			var setupErr error
			reached, release := r.holdWrites(t, s.id, 1, func() {
				switch tc {
				case "undecodable":
					r.reads.arm(s.id, func() { _, setupErr = interests.Put(s.id, []byte("not a json interest record")) }, nil, nil)
				case "deleted_at_the_leader":
					r.reads.arm(s.id, func() { setupErr = interests.Delete(s.id) }, nil, nil)
				case "read_fails":
					r.reads.arm(s.id, nil, nil, errTesterFenceRead)
				default:
					r.reads.arm(s.id, nil, nil, nil)
				}
			})
			answer := r.register(t, s, kept, topicT)
			receiveHold(t, "the registration's record write", reached)
			if code := r.adminDelete(t, s.id); code >= http.StatusMultipleChoices {
				t.Fatalf("setup: the delete answered %d", code)
			}
			close(release)
			got := testwait.Receive(t, "the registration's answer", answer)
			if setupErr != nil {
				t.Fatalf("setup: %v", setupErr)
			}
			record, found, err := r.c.a.known.Read(testwait.Context(t), s.id)
			t.Logf("OBSERVE %s: the registration answered %d %s, Retry-After %q; the row's leader reads armed %d; the record holds %v (found %t, %v)",
				tc, got.Code, strings.TrimSpace(firstLine(got.Body.String())), got.Header().Get("Retry-After"), r.reads.hits.Load(), record.Topics, found, err)
			if tc == "control_row_as_stored" {
				if got.Code != http.StatusOK || (found && slices.Contains(record.Topics, topicT)) {
					t.Errorf("control: the registration answered %d and the record holds %v; want 200 and no %s", got.Code, record.Topics, topicT)
				}
				return
			}
			if r.reads.hits.Load() != 1 {
				t.Fatalf("setup: the row's leader read after the landing ran %d times", r.reads.hits.Load())
			}
			if got.Code != http.StatusServiceUnavailable {
				t.Errorf("the registration answered %d %s with a row its reconcile cannot judge; want the retryable 503", got.Code, got.Body.String())
			}
		})
	}
}

// The reviewer's set 2 item 3 against c4b6c982 (b0801a27 item 3): a newer registration loses a
// re-added topic with no conflict. First registration A adds kept and T and is held before its
// record; the session's interests are deleted; A's record lands; at A's reconcile's leader read of
// the row (empty), registration B of the same session through another listener re-adds kept and T
// with A's title and capabilities, and lands; then A's reconcile writes. The record must hold T,
// which the row holds. Control: no B.
func TestTesterAttackARegistrationThatReaddsTheTopicsKeepsThemOverAnOlderReconcile(t *testing.T) {
	t.Parallel()
	const kept, topicT = "notifications.team.tester-readd-kept", "notifications.team.tester-readd-t"
	for _, readd := range []bool{true, false} {
		name := "b_readds_kept_and_t_inside_a_s_row_read"
		if !readd {
			name = "control_no_b"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newTesterFenceRig(t)
			s := newCauseSession(t, "readd")
			b := r.c.second(t, causeRigConfig{})
			body := maps.Clone(s.body)
			body["topics"] = []string{kept, topicT}
			encoded := s.encoded(t, body)
			bCode := 0
			registerB := func() {
				if readd && bCode == 0 {
					bCode = b.send(http.MethodPost, "/v1/interests/subscribe", encoded, nil).Code
				}
			}
			reached, release := r.holdWrites(t, s.id, 1, func() { r.reads.arm(s.id, nil, registerB, nil) })
			answer := r.register(t, s, kept, topicT)
			receiveHold(t, "A's record write", reached)
			if code := r.adminDelete(t, s.id); code >= http.StatusMultipleChoices {
				t.Fatalf("setup: the delete answered %d", code)
			}
			close(release)
			got := testwait.Receive(t, "A's answer", answer)
			inRead := bCode != 0
			registerB()
			topics, found := r.record(t, s.id)
			row := testerRowTopics(t, r.c.url, s.id)
			t.Logf("OBSERVE %s: B ran inside A's row read %t (row reads armed %d); A answered %d; B answered %d; the row holds %v; the record holds %v (found %t)",
				name, inRead, r.reads.hits.Load(), got.Code, bCode, row, topics, found)
			if !readd {
				if found && slices.Contains(topics, topicT) {
					t.Errorf("control: after the delete the record holds %v; want no %s", topics, topicT)
				}
				return
			}
			if bCode != http.StatusOK {
				t.Fatalf("setup: B's registration answered %d", bCode)
			}
			if slices.Contains(row, topicT) && (!found || !slices.Contains(topics, topicT)) {
				t.Errorf("the row holds %v and the record %v (found %t); want %s, which B re-added", row, topics, found, topicT)
			}
		})
	}
}

// The reviewer's set 2 item 4 against c4b6c982 (b0801a27 item 4): a held registration after an
// effective removal whose reconcile fails. The session's record stands with kept; a registration
// adding T is held at its record write; the unsubscribe of T succeeds; then the held write is let go
// and the next leader read of the row (the registration's reconcile) fails. The record must not end
// with T. Control: the reconcile's read answered.
func TestTesterAttackAHeldRegistrationAfterAnEffectiveRemovalLandsNothingWhenItsReconcileFails(t *testing.T) {
	t.Parallel()
	const kept, topicT = "notifications.team.tester-effective-kept", "notifications.team.tester-effective-t"
	for _, fails := range []bool{true, false} {
		name := "the_registrations_reconcile_read_fails"
		if !fails {
			name = "control_the_reconcile_read_answered"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newTesterFenceRig(t)
			s := newCauseSession(t, "effective")
			if got := testwait.Receive(t, "the first registration", r.register(t, s, kept)); got.Code != http.StatusOK {
				t.Fatalf("setup: the first registration answered %d %s", got.Code, got.Body.String())
			}
			var failure error
			if fails {
				failure = errTesterFenceRead
			}
			reached, release := r.holdWrites(t, s.id, 1, nil)
			answer := r.register(t, s, kept, topicT)
			receiveHold(t, "the registration adding T's record write", reached)
			unsubscribed := testerUnsubscribe(r.c.a, s.id, topicT)
			r.reads.arm(s.id, nil, nil, failure)
			close(release)
			got := testwait.Receive(t, "the registration adding T's answer", answer)
			topics, found := r.record(t, s.id)
			t.Logf("OBSERVE %s: the unsubscribe answered %d; the held registration answered %d %s; the row's leader reads armed %d; the row holds %v; the record holds %v (found %t)",
				name, unsubscribed, got.Code, strings.TrimSpace(firstLine(got.Body.String())), r.reads.hits.Load(), testerRowTopics(t, r.c.url, s.id), topics, found)
			if unsubscribed != http.StatusOK {
				t.Fatalf("setup: the unsubscribe answered %d", unsubscribed)
			}
			if found && slices.Contains(topics, topicT) {
				t.Errorf("the record holds %v after the unsubscribe of %s took it off the row; want it fenced", topics, topicT)
			}
		})
	}
}

// The reviewer's set 2 item 5 against c4b6c982 (b0801a27 item 5): retention from the removal. A
// session registers at t0 with kept and T, unsubscribes T at t0 + 10 days and sends nothing more; at
// t0 + 30 days + 1 hour, inside t1 + 30 days, the store must still answer its record. Control: no
// unsubscribe, where the record is past its retention.
func TestTesterAttackARemovalMovesTheTimeOfARecordInsideItsRetention(t *testing.T) {
	t.Parallel()
	const kept, topicT = "notifications.team.tester-retention-kept", "notifications.team.tester-retention-t"
	for _, remove := range []bool{true, false} {
		name := "unsubscribe_t_at_t0_plus_10_days"
		if !remove {
			name = "control_no_unsubscribe"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newKnownSessionRig(t)
			id := "ses_tester_retention_" + map[bool]string{true: "removed", false: "control"}[remove]
			rig.register(t, id, map[string]any{"topics": []string{kept, topicT}})
			first := rig.record(t, id)
			rig.clock.Advance(10 * 24 * time.Hour)
			if remove {
				rig.post(t, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, id, topicT))
			}
			moved, _ := rig.known.Get(id)
			rig.clock.Advance(session.KnownSessionRetention - 10*24*time.Hour + time.Hour)
			later, found := rig.known.Get(id)
			t.Logf("OBSERVE %s: last_seen at t0 %d; after the unsubscribe %d, topics %v; at t0 + 30 days + 1 hour found %t (last_seen %d, topics %v)",
				name, first.LastSeen, moved.LastSeen, moved.Topics, found, later.LastSeen, later.Topics)
			if remove && !found {
				t.Errorf("the record of %s, whose unsubscribe came at t0 + 10 days, is gone at t0 + 30 days + 1 hour; want it readable until t1 + 30 days", id)
			}
			if !remove && found {
				t.Errorf("control: the record of %s is still answered past t0 + 30 days with no later write", id)
			}
		})
	}
}
