package outbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	envoystore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const zzPairText = "whose attempt both builds"

type zzClaims struct {
	roles.ClaimStore
	failing atomic.Bool
}

func (c *zzClaims) RoleClaim(ctx context.Context, role string) (envoystore.RoleClaim, error) {
	if c.failing.Load() {
		return envoystore.RoleClaim{}, errors.New("the role claim store is unavailable")
	}
	return c.ClaimStore.RoleClaim(ctx, role)
}

type zzLaterLane struct {
	*laneScene
	claims  *zzClaims
	written []model.Event
	pair    int64
	next    int64
	post    string
	before  map[string]string
}

func zzReads() []string {
	return append(slices.Clone(storetest.PostCommentSideReads), storetest.PostMessageSideReads...)
}

// newZZLaterLane writes 20 events of one owner, due in one pass, on a real stream that takes batches. The issue routes to a role
// that a live session holds. The 10th event is a comment whose mention of that role a later release sends alone, so this build
// owes it no forward; the 11th is a person's message, whose forward to the same holder this build owes.
func newZZLaterLane(t *testing.T) *zzLaterLane {
	t.Helper()
	s := &zzLaterLane{laneScene: newLaneScene(t)}
	rig := newRoleRigOn(t, s.url, s.client, s.conn)
	rig.claim(t, laterHeldRole, laterPaired, session.SessionEntry{SelfSubscribed: true})
	deps := rig.deps()
	s.claims = &zzClaims{ClaimStore: deps.RoleClaims}
	s.outbox.deps.RoleClaims, s.outbox.deps.Sessions = s.claims, deps.Sessions
	laterExec(t, s.database, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
	laterExec(t, s.database, "the issue's role route", `update issues set route = $2 where key = $1`, relayIssue, "role:"+laterHeldRole)
	thread := seedLaterCarriedRows(t, s.database, "a carried thread", laterCarried)
	s.written = s.append(t, 9, 0, 0, 0)
	s.post, s.pair = seedLaterRolePair(t, s.database, &relayRig{database: s.database, broker: s.broker}, thread, laterHeldRole)
	s.written = append(s.written, model.Event{ID: s.pair, Type: "comment.created"})
	s.written = append(s.written, s.append(t, 10, 10, 0, 11)...)
	s.next = s.written[10].ID
	s.before = storetest.LaterReleaseRows(t, s.database, []string{s.post}, zzReads()...)
	return s
}

func (s *zzLaterLane) topicSubjects(kind string) []string {
	return []string{contracts.LegacyDispatchIssueSubject("T-1", kind), contracts.DispatchIssueSubject("TT", "T-1", kind)}
}

func (s *zzLaterLane) topicSends(t *testing.T) (stored int, order []int64, forwards []int64) {
	t.Helper()
	topics := append(s.topicSubjects("message.created"), s.topicSubjects("comment.created")...)
	for _, message := range streamMessages(t, s.conn) {
		id := envelopeEventID(t, message.Data)
		switch {
		case slices.Contains(topics, message.Subject):
			stored++
			order = append(order, id)
		case message.Subject == contracts.LegacyAgentSubject(laterPaired):
			forwards = append(forwards, id)
		default:
			t.Fatalf("the stream holds event %d on %s, want the owner's topics and the holder's subject alone", id, message.Subject)
		}
	}
	return stored, order, forwards
}

// requireDelivered is the end every case must reach: each event stored once on each of its two topics, in the owner's order, the
// 11th event's forward once, the 10th event's forward never, every event marked, and the later release's rows as they were.
func (s *zzLaterLane) requireDelivered(t *testing.T) {
	t.Helper()
	_, order, forwards := s.topicSends(t)
	want := make([]int64, 0, 2*len(s.written))
	for _, event := range s.written {
		want = append(want, event.ID, event.ID)
	}
	if !slices.Equal(order, want) {
		t.Fatalf("the owner's topics hold events %v, want each once a subject in order %v", order, want)
	}
	if !slices.Equal(forwards, []int64{s.next}) {
		t.Fatalf("the holder was sent events %v, want the 11th event %d alone: a later release sends the 10th's (%d)", forwards, s.next, s.pair)
	}
	s.publisher.mu.Lock()
	requests := slices.Clone(s.publisher.requests)
	s.publisher.mu.Unlock()
	for _, request := range requests {
		if request.SourceEventID == fmt.Sprint(s.pair) {
			t.Fatalf("this build sent the 10th event's forward %+v, which a later release sends alone", request)
		}
	}
	for index, event := range s.written {
		if publishedAt(t, s.database, event.ID) == nil {
			t.Fatalf("event %d of the lane (%d) is unpublished", index+1, event.ID)
		}
	}
	recorded, _ := publishedDestinations(t, s.database, s.pair)
	for _, destination := range recorded {
		if strings.HasPrefix(destination, contracts.RoleTopicPrefix) {
			t.Fatalf("the 10th event records %v delivered, want no role topic: this build sent it to no holder", recorded)
		}
	}
	if after := storetest.LaterReleaseRows(t, s.database, []string{s.post}, zzReads()...); !maps.Equal(s.before, after) {
		t.Fatalf("the later release's rows changed:\n%s", storetest.LaterReleaseDiff(s.before, after))
	}
}

func (s *zzLaterLane) requireOneBatch(t *testing.T, topics int) {
	t.Helper()
	calls, singles := s.publisher.snapshot()
	if len(calls) != 1 || len(calls[0].items) != topics || calls[0].outcome.Err != nil || calls[0].outcome.Stored != topics || len(singles) != 0 {
		t.Fatalf("batches %+v and %d single publishes, want one covered batch of %d topic sends", calls, len(singles), topics)
	}
}

func (s *zzLaterLane) cutAt(t *testing.T, contains string, handed, storedBefore int) {
	t.Helper()
	s.publisher.firstGate = make(chan struct{})
	held := s.proxy.Withhold("", contains)
	defer held.Drop()
	run := s.scanHandingOff(t, handed, held)
	call := s.firstBatch(t, run)
	if !errors.Is(call.outcome.Err, bus.ErrBatchStopped) || call.outcome.Stored > storedBefore {
		t.Fatalf("the batch that lost a send = %+v, want it stopped with at most %d stored", call.outcome, storedBefore)
	}
	if stored, _, forwards := s.topicSends(t); stored != storedBefore || len(forwards) != 0 {
		t.Fatalf("at the cut the stream holds %d topic sends and forwards %v, want %d and none", stored, forwards, storedBefore)
	}
	if publishedAt(t, s.database, s.pair) != nil {
		t.Fatal("the 10th event is marked published while its topic sends are lost")
	}
	held.Drop()
	s.publisher.releaseFirst()
	run.await(t)
}

func TestZZALaterReleasesSendBesideALaneWindow(t *testing.T) {
	t.Parallel()
	t.Run("one covered batch", func(t *testing.T) {
		t.Parallel()
		s := newZZLaterLane(t)
		s.scan(t).await(t)
		s.requireOneBatch(t, 40)
		s.requireDelivered(t)
	})
	t.Run("the batch loses the event itself", func(t *testing.T) {
		t.Parallel()
		s := newZZLaterLane(t)
		s.cutAt(t, zzPairText, 40, 18)
		s.requireDelivered(t)
	})
	t.Run("the batch loses an earlier event", func(t *testing.T) {
		t.Parallel()
		s := newZZLaterLane(t)
		s.cutAt(t, "lane-event-005-only", 38, 8)
		s.requireDelivered(t)
	})
	t.Run("a stop with the batch unanswered", func(t *testing.T) {
		t.Parallel()
		s := newZZLaterLane(t)
		commit, late := s.proxy.WithholdPublishAck(bus.Stream, 40), s.proxy.WithholdPublishAck(bus.Stream, 41)
		defer commit.Drop()
		defer late.Drop()
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		run := s.scanUntil(ctx)
		testwait.Until(t, "the lane's 40 topic sends stored", func() (int, bool) {
			stored, _, _ := s.topicSends(t)
			return stored, stored == 40
		})
		testwait.Until(t, "the batch's last answer withheld", func() (int, bool) {
			held := commit.Count() + late.Count()
			return held, held != 0
		})
		stop()
		testwait.Receive(t, "the stopped outbox's scan to return", run.done)
		last := s.written[len(s.written)-1]
		if row := readRefusedRow(t, s.database, last.ID); row.publishedAt != nil || row.attempts != 0 || row.nextAttempt != nil {
			t.Fatalf("the last event has %+v after the stop, want it released with nothing scheduled", row)
		}
		t.Logf("at the stop the 10th event is marked %t", publishedAt(t, s.database, s.pair) != nil)
		commit.Drop()
		late.Drop()
		s.scan(t).await(t)
		s.requireDelivered(t)
	})
	t.Run("the holder cannot be read at first", func(t *testing.T) {
		t.Parallel()
		s := newZZLaterLane(t)
		s.claims.failing.Store(true)
		run := s.scan(t)
		testwait.Receive(t, "the pass whose role lookup fails to return", run.done)
		if run.end.fenced || run.end.natsLost {
			t.Fatalf("the pass ended %+v, want neither the hold nor NATS lost", run.end)
		}
		s.requireOneBatch(t, 40)
		if _, _, forwards := s.topicSends(t); len(forwards) != 0 {
			t.Fatalf("the holder was sent events %v while nobody could read who holds the role", forwards)
		}
		if publishedAt(t, s.database, s.pair) != nil {
			t.Fatal("the 10th event is marked published while its role lookup fails, want its session copies retried")
		}
		s.claims.failing.Store(false)
		s.makeDue(t)
		s.scan(t).await(t)
		s.requireOneBatch(t, 40)
		s.requireDelivered(t)
	})
}
