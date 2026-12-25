package main

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The reviewer's item (3) at #12513's e443618b, a second first registration racing, through another
// listener so that neither waits on the other's session lock: registration A of a session (kept, T)
// through listener a and registration B of the same session (kept, U) through listener b are both
// admitted over no record and both held at their record writes; then the session's interests are
// deleted through a, and the two writes are let go, A's first or B's first. The record must hold
// neither T nor U, both of which the delete took off the row. Control: no delete, the record holds
// the topics of the write that landed.
func TestTesterAttackASecondFirstRegistrationThroughAnotherListenerLeavesNoDeletedTopic(t *testing.T) {
	t.Parallel()
	const kept, topicT, topicU = "notifications.team.tester-cross-kept", "notifications.team.tester-cross-t", "notifications.team.tester-cross-u"
	for _, tc := range []struct {
		name     string
		bFirst   bool
		noDelete bool
	}{
		{"a_released_first", false, false},
		{"b_released_first", true, false},
		{"control_no_delete", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTesterFenceRig(t)
			b := r.c.second(t, causeRigConfig{})
			s := newCauseSession(t, "cross")
			reachedA, releaseA := r.holdWrites(t, s.id, 1, nil)
			reachedB, releaseB := make(chan struct{}), make(chan struct{})
			held := false
			b.known.SetRegistrationWriteFault(func(_ context.Context, sessionID string) error {
				if sessionID == s.id && !held {
					held = true
					close(reachedB)
					<-releaseB
				}
				return nil
			})
			t.Cleanup(func() { b.known.SetRegistrationWriteFault(nil) })
			answerA := r.register(t, s, kept, topicT)
			receiveHold(t, "A's record write", reachedA)
			bodyB := maps.Clone(s.body)
			bodyB["topics"] = []string{kept, topicU}
			encodedB := s.encoded(t, bodyB)
			answerB := make(chan *httptest.ResponseRecorder, 1)
			go func() { answerB <- b.send(http.MethodPost, "/v1/interests/subscribe", encodedB, nil) }()
			select {
			case <-reachedB:
			case <-time.After(20 * time.Second):
				close(releaseA)
				close(releaseB)
				t.Fatalf("setup: B's record write never reached its hold")
			}
			if !tc.noDelete {
				if code := r.adminDelete(t, s.id); code >= http.StatusMultipleChoices {
					t.Fatalf("setup: the delete answered %d", code)
				}
			}
			var gotA, gotB *httptest.ResponseRecorder
			if tc.bFirst {
				close(releaseB)
				gotB = testwait.Receive(t, "B's answer", answerB)
				close(releaseA)
				gotA = testwait.Receive(t, "A's answer", answerA)
			} else {
				close(releaseA)
				gotA = testwait.Receive(t, "A's answer", answerA)
				close(releaseB)
				gotB = testwait.Receive(t, "B's answer", answerB)
			}
			topics, found := r.record(t, s.id)
			t.Logf("OBSERVE %s: A answered %d; B answered %d %s; a's fence reads %d; the row holds %v; the record holds %v (found %t); a logged the fence's WARN %d, b %d",
				tc.name, gotA.Code, gotB.Code, strings.TrimSpace(firstLine(gotB.Body.String())), r.reads.hits.Load(), testerRowTopics(t, r.c.url, s.id), topics, found,
				r.c.a.logCount(testerFenceWarn, s.id), b.logCount(testerFenceWarn, s.id))
			if tc.noDelete {
				if !found || !(slices.Contains(topics, topicT) || slices.Contains(topics, topicU)) {
					t.Errorf("control: with no delete the record holds %v (found %t); want T or U", topics, found)
				}
				return
			}
			for _, got := range []*httptest.ResponseRecorder{gotA, gotB} {
				if got.Code != http.StatusOK && got.Code != http.StatusServiceUnavailable {
					t.Errorf("a registration answered %d %s; want 200 or 503", got.Code, got.Body.String())
				}
			}
			if found && (slices.Contains(topics, topicT) || slices.Contains(topics, topicU)) {
				t.Errorf("after the delete the record holds %v; want neither %s nor %s", topics, topicT, topicU)
			}
		})
	}
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	if len(line) > 160 {
		return line[:160]
	}
	return line
}
