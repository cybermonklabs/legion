package outbox

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	zzClaimant    = "lane-claimant"
	zzMentionText = "a comment that mentions the claimant"
)

type zzWaitingLane struct {
	*laneScene
	written []model.Event
	comment string
	tenth   int64
	next    int64
}

// newZZWaitingLane writes 20 events of one owner, due in one pass, on a real stream that takes batches. A session holds the issue,
// so it is owed a copy of each event that a person writes. The 10th event is a person's comment that mentions that same session, and
// the mention is still being sent; the 11th is a person's message.
func newZZWaitingLane(t *testing.T) *zzWaitingLane {
	t.Helper()
	s := &zzWaitingLane{laneScene: newLaneScene(t)}
	alice := model.Actor{Kind: "user", ID: "alice"}
	target := "session:" + zzClaimant
	claimIssue(t, s.database, "T-1", model.Actor{Kind: "session", ID: zzClaimant})
	s.written = s.append(t, 9, 0, 0, 0)
	s.comment = seedComment(t, s.database, "T-1", alice, zzMentionText, nil)
	seedRetriedDelivery(t, s.database, s.comment, target, zzClaimant)
	event := appendEvent(t, s.database, s.broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: s.comment, IssueKey: new("T-1"), Author: alice, Body: zzMentionText,
			Mentions: []model.Mention{{Target: target, Delivery: "steer"}},
		}},
	})
	seedIntents(t, s.database, event, s.comment)
	s.written = append(append(s.written, event), s.append(t, 10, 10, 0, 11)...)
	s.tenth, s.next = event.ID, s.written[10].ID
	return s
}

func (s *zzWaitingLane) stream(t *testing.T) (topics, copies []int64) {
	t.Helper()
	var subjects []string
	for _, kind := range []string{"message.created", "comment.created"} {
		subjects = append(subjects, contracts.LegacyDispatchIssueSubject("T-1", kind), contracts.DispatchIssueSubject("TT", "T-1", kind))
	}
	for _, message := range streamMessages(t, s.conn) {
		id := envelopeEventID(t, message.Data)
		switch {
		case slices.Contains(subjects, message.Subject):
			topics = append(topics, id)
		case message.Subject == contracts.LegacyAgentSubject(zzClaimant):
			copies = append(copies, id)
		default:
			t.Fatalf("the stream holds event %d on %s, want the owner's topics and the claimant's subject alone", id, message.Subject)
		}
	}
	return topics, copies
}

func (s *zzWaitingLane) requireTopicsOnceInOrder(t *testing.T) {
	t.Helper()
	want := make([]int64, 0, 2*len(s.written))
	for _, event := range s.written {
		want = append(want, event.ID, event.ID)
	}
	if topics, _ := s.stream(t); !slices.Equal(topics, want) {
		t.Fatalf("the owner's topics hold events %v, want each once a subject in order %v", topics, want)
	}
}

// requireWaiting is the lane while the mention is still being sent: every topic send is stored, the claimant has neither copy, and the
// 10th and 11th events alone wait, with no attempt counted.
func (s *zzWaitingLane) requireWaiting(t *testing.T) {
	t.Helper()
	s.requireTopicsOnceInOrder(t)
	if _, copies := s.stream(t); len(copies) != 0 {
		t.Fatalf("the claimant was sent events %v while its mention in the 10th event (%d) was still being sent, want none", copies, s.tenth)
	}
	for index, event := range s.written {
		row := readRefusedRow(t, s.database, event.ID)
		waits := event.ID == s.tenth || event.ID == s.next
		if (row.publishedAt == nil) != waits || row.attempts != 0 {
			t.Fatalf("event %d of the lane (%d) has %+v, want unpublished %t with no attempt counted", index+1, event.ID, row, waits)
		}
	}
}

func (s *zzWaitingLane) requireDelivered(t *testing.T, want ...int64) {
	t.Helper()
	s.requireTopicsOnceInOrder(t)
	if _, copies := s.stream(t); !slices.Equal(copies, want) {
		t.Fatalf("the claimant was sent events %v, want %v (10th %d, 11th %d)", copies, want, s.tenth, s.next)
	}
	for index, event := range s.written {
		if row := readRefusedRow(t, s.database, event.ID); row.publishedAt == nil || row.attempts != 0 {
			t.Fatalf("event %d of the lane (%d) has %+v, want it published with no attempt counted", index+1, event.ID, row)
		}
	}
}

func (s *zzWaitingLane) requireOneCoveredBatch(t *testing.T) {
	t.Helper()
	calls, _ := s.publisher.snapshot()
	if len(calls) != 1 || len(calls[0].items) != 40 || calls[0].outcome.Err != nil || calls[0].outcome.Stored != 40 {
		t.Fatalf("batches %+v, want one covered batch of the lane's 40 topic sends", calls)
	}
}

// settle ends the mention in state and runs passes until the lane has nothing due.
func (s *zzWaitingLane) settle(t *testing.T, state string) {
	t.Helper()
	settleMentions(t, s.database, s.comment, state)
	for range 2 {
		s.makeDue(t)
		s.scan(t).await(t)
	}
}

func TestZZACopyThatWaitsOnItsMentionBesideALaneWindow(t *testing.T) {
	t.Parallel()
	t.Run("one covered batch, then the mention is sent", func(t *testing.T) {
		t.Parallel()
		s := newZZWaitingLane(t)
		s.scan(t).await(t)
		s.requireOneCoveredBatch(t)
		s.requireWaiting(t)
		s.settle(t, "sent")
		s.requireOneCoveredBatch(t)
		s.requireDelivered(t, s.next)
	})
	t.Run("one covered batch, then the mention fails", func(t *testing.T) {
		t.Parallel()
		s := newZZWaitingLane(t)
		s.scan(t).await(t)
		s.requireOneCoveredBatch(t)
		s.requireWaiting(t)
		s.settle(t, "failed")
		s.requireOneCoveredBatch(t)
		s.requireDelivered(t, s.tenth, s.next)
	})
	t.Run("the batch loses the comment", func(t *testing.T) {
		t.Parallel()
		s := newZZWaitingLane(t)
		s.publisher.firstGate = make(chan struct{})
		held := s.proxy.Withhold("", zzMentionText)
		defer held.Drop()
		run := s.scanHandingOff(t, 40, held)
		if call := s.firstBatch(t, run); !errors.Is(call.outcome.Err, bus.ErrBatchStopped) || call.outcome.Stored > 18 {
			t.Fatalf("the batch that lost the comment = %+v, want it stopped with at most 18 stored", call.outcome)
		}
		if topics, copies := s.stream(t); len(topics) != 18 || len(copies) != 0 {
			t.Fatalf("at the cut the stream holds topic sends %v and copies %v, want the first 9 events' and none", topics, copies)
		}
		held.Drop()
		s.publisher.releaseFirst()
		run.await(t)
		s.requireWaiting(t)
		s.settle(t, "failed")
		s.requireDelivered(t, s.tenth, s.next)
	})
	t.Run("a stop with the batch unanswered", func(t *testing.T) {
		t.Parallel()
		s := newZZWaitingLane(t)
		commit := s.proxy.WithholdPublishAck(bus.Stream, 40)
		defer commit.Drop()
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		run := s.scanUntil(ctx)
		testwait.Receive(t, "the batch's last answer withheld", commit.Held())
		stop()
		testwait.Receive(t, "the stopped outbox's scan to return", run.done)
		s.requireTopicsOnceInOrder(t)
		if _, copies := s.stream(t); len(copies) != 0 {
			t.Fatalf("at the stop the claimant was sent events %v while its mention was still being sent, want none", copies)
		}
		for _, id := range []int64{s.tenth, s.next, s.written[19].ID} {
			if row := readRefusedRow(t, s.database, id); row.publishedAt != nil || row.attempts != 0 {
				t.Fatalf("after the stop event %d has %+v, want it unpublished with no attempt counted", id, row)
			}
		}
		commit.Drop()
		s.makeDue(t)
		s.scan(t).await(t)
		s.requireWaiting(t)
		s.settle(t, "sent")
		s.requireDelivered(t, s.next)
	})
}
