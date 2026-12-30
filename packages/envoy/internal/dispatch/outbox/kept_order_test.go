package outbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
)

type watchedLanes struct {
	KeptLaneReader
	fails   atomic.Int32
	cursors atomic.Int32
}

func (l *watchedLanes) ReadKeptRoleCursor(ctx context.Context, role string) (envoybustest.StoredKeptRoleCursor, error) {
	l.cursors.Add(1)
	if l.fails.Add(-1) >= 0 {
		return envoybustest.StoredKeptRoleCursor{}, errors.New("the lane's cursor was not read")
	}
	return l.KeptLaneReader.ReadKeptRoleCursor(ctx, role)
}

type cutForward struct {
	Publisher
	subject string
	cut     func()
	taken   atomic.Bool
}

func (p *cutForward) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return cutForwardWindow{Sender: p.Publisher.WindowUntil(deadline), publisher: p}
}

type cutForwardWindow struct {
	envoybustest.Sender
	publisher *cutForward
}

func (w cutForwardWindow) Request(subject string, item contracts.Envelope, opts envoybustest.RequestOptions) <-chan error {
	sent := w.Sender.Request(subject, item, opts)
	if subject != w.publisher.subject || !w.publisher.taken.CompareAndSwap(false, true) {
		return sent
	}
	answer := make(chan error, 1)
	go func() {
		stored := <-sent
		w.publisher.cut()
		answer <- fmt.Errorf("the stop cut the answer of a forward the stream answered %v: %w", stored, envoybustest.ErrNotAcknowledged)
	}()
	return answer
}

func (r *roleRig) requirePublished(t *testing.T, what string, id int64) {
	t.Helper()
	if publishedAt(t, r.database, id) == nil {
		attempts, failure, reached := eventState(t, r.database, id)
		t.Fatalf("%s was not published: attempt_count %d, publish_error %s, reached %v", what, attempts, publishFailure(failure), reached)
	}
}

func TestARolesLaterEventsFollowTheKeptCopyItsHolderWasNotGiven(t *testing.T) {
	t.Parallel()
	const underTheOlderKeep, betweenTheScans, underTheLaterKeep = 0, 1, 2
	for _, row := range []struct {
		name             string
		role             string
		claimed          int
		handoverFails    int32
		stopsUnderTheAck bool
	}{
		{name: "the role was claimed after the older event was kept", role: "kept-order-claimed-later", claimed: betweenTheScans},
		{name: "the older event's handover failed", role: "kept-order-handover-failed", claimed: underTheOlderKeep, handoverFails: 1},
		{name: "the pass stopped in the later event's handover", role: "kept-order-stopped", claimed: underTheLaterKeep, stopsUnderTheAck: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			const holder, key = "ses_kept_order", "T-1"
			alice := model.Actor{Kind: "user", ID: "alice"}
			rig.silent(t, contracts.RoleTopicPrefix+row.role)
			recv := rig.receiver(t, holder)
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			claimed := make(chan error, 1)
			claimAt := func(moment int) {
				if row.claimed == moment {
					claimed <- rig.claimUnder(row.role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
				}
			}
			publisher := &takenKeeps{Publisher: rig.client, takers: []func(func() <-chan error) <-chan error{
				func(publish func() <-chan error) <-chan error {
					claimAt(underTheOlderKeep)
					return publish()
				},
				func(publish func() <-chan error) <-chan error {
					claimAt(underTheLaterKeep)
					if !row.stopsUnderTheAck {
						return publish()
					}
					stored := <-publish()
					stop()
					return answered(stored)
				},
			}}
			lanes := &watchedLanes{KeptLaneReader: rig.client}
			lanes.fails.Store(row.handoverFails)
			deps := rig.publisherOn(publisher)
			deps.KeptLanes = lanes
			outbox := holding(t, deps)

			older := rig.routedEvent(t, key, row.role, alice)
			outbox.scan(ctx, unfenced{})
			if held := row.handoverFails > 0; (publishedAt(t, rig.database, older.ID) == nil) != held {
				t.Fatalf("after its keep the older event is published %t, want %t: it stays pending only while a live holder does not have it", held, !held)
			}
			if taken := recv.receivedNow(t, rig.client); len(taken) != 0 {
				t.Fatalf("setup: the holder was given %v before the later event was written, want nothing", eventIDs(taken))
			}
			if row.handoverFails > 0 {
				dueNow(t, rig.database, older.ID)
			}
			claimAt(betweenTheScans)
			later := rig.laterEvent(t, key, alice)
			outbox.scan(ctx, unfenced{})
			if err := testwait.Receive(t, "the holder's claim", claimed); err != nil {
				t.Fatalf("claim role %s: %v", row.role, err)
			}
			if row.stopsUnderTheAck {
				if publishedAt(t, rig.database, later.ID) != nil {
					t.Fatal("setup: the later event was published though the stop cut its handover")
				}
				dueNow(t, rig.database, later.ID)
				outbox.scan(context.Background(), unfenced{})
			}

			rig.requirePublished(t, "the older event", older.ID)
			rig.requirePublished(t, "the later event", later.ID)
			inOrder := []string{fmt.Sprintf("dispatch-%d", older.ID), fmt.Sprintf("dispatch-%d", later.ID)}
			if taken := eventIDs(recv.receivedNow(t, rig.client)); !slices.Equal(taken, inOrder) {
				t.Fatalf("the holder was given %v, want %v: the copy that waited on its role's kept lane, then the later event", taken, inOrder)
			}
			if copies := eventIDs(keptCopies(t, rig.client, row.role)); !slices.Equal(copies, inOrder) {
				t.Fatalf("role %s's kept lane holds %v, want %v, each once", row.role, copies, inOrder)
			}

			lane := keptLane(t, rig.client, row.role)
			keptLanes{client: rig.client}.end(t, row.role, lane[len(lane)-1].Sequence, 0)
			last := rig.laterEvent(t, key, alice)
			outbox.scan(context.Background(), unfenced{})
			rig.requirePublished(t, "the event written after the drain", last.ID)
			if taken, want := eventIDs(recv.receivedNow(t, rig.client)), append(inOrder, fmt.Sprintf("dispatch-%d", last.ID)); !slices.Equal(taken, want) {
				t.Fatalf("the holder was given %v once a drain had passed the lane, want %v", taken, want)
			}
			if copies := eventIDs(keptCopies(t, rig.client, row.role)); !slices.Equal(copies, inOrder) {
				t.Fatalf("role %s's kept lane holds %v, want no copy of the event that went straight to the holder", row.role, copies)
			}
		})
	}
}

func TestACommentHandedOverAgainKeepsItsFirstMessageID(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		role    string
		drained bool
	}{
		{name: "its copy waits on the lane", role: "kept-order-comment-waits"},
		{name: "a drain passed its copy", role: "kept-order-comment-drained", drained: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			const holder, target = "ses_kept_order_mentioned", "session:ses_kept_order_mentioned"
			rig.silent(t, contracts.RoleTopicPrefix+row.role)
			event, commentID := mentioningComment(t, rig, row.role, target, holder)
			subject := contracts.LegacyAgentSubject(holder)
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			claimed := make(chan error, 1)
			outbox := holding(t, rig.publisherOn(&cutForward{subject: subject, cut: stop, Publisher: claimedUnderTheKeep(rig.client, func() {
				claimed <- rig.claimUnder(row.role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
			})}))

			outbox.scan(ctx, unfenced{})

			if err := testwait.Receive(t, "the claim made under the keep", claimed); err != nil {
				t.Fatalf("claim role %s: %v", row.role, err)
			}
			first := []string{envoybustest.ForwardMsgID(
				contracts.AgentSendDedupeKey(holder, model.CommentMentionIdempotencyKey(commentID, target, "steer", 1)), subject)}
			if stored := storedMsgIDs(t, rig.conn, subject); !slices.Equal(stored, first) || publishedAt(t, rig.database, event.ID) != nil {
				t.Fatalf("setup: the stream holds %v on %s and the comment is published %t, want %v and a comment to send again",
					stored, subject, publishedAt(t, rig.database, event.ID) != nil, first)
			}
			seedDelivery(t, rig.database, commentID, target, holder, "failed")
			if row.drained {
				keptLanes{client: rig.client}.end(t, row.role, keptLane(t, rig.client, row.role)[0].Sequence, 0)
			}
			dueNow(t, rig.database, event.ID)

			outbox.scan(context.Background(), unfenced{})

			rig.requirePublished(t, "the comment", event.ID)
			if stored := storedMsgIDs(t, rig.conn, subject); !slices.Equal(stored, first) {
				t.Fatalf("the stream holds %v on %s once the comment's second mention failed, want the first forward alone: %v", stored, subject, first)
			}
		})
	}
}

func TestAnEventWhoseRolesKeptLaneWasNotReadGoesThroughThatLane(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		role    string
		fails   int32
		retried bool
		cursors int32
	}{
		{name: "the look failed", role: "kept-order-look-failed", fails: 1, cursors: 2},
		{name: "the look and the handover's read failed", role: "kept-order-reads-failed", fails: 2, retried: true, cursors: 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			const holder = "ses_kept_order_unread"
			alice := model.Actor{Kind: "user", ID: "alice"}
			rig.silent(t, contracts.RoleTopicPrefix+row.role)
			recv := rig.receiver(t, holder)
			rig.claim(t, row.role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
			event := rig.routedEvent(t, "T-1", row.role, alice)
			lanes := &watchedLanes{KeptLaneReader: rig.client}
			lanes.fails.Store(row.fails)
			deps := rig.deps()
			deps.KeptLanes = lanes
			outbox := holding(t, deps)

			outbox.scan(context.Background(), unfenced{})
			if row.retried {
				attempts, failure, _ := eventState(t, rig.database, event.ID)
				if taken := recv.receivedNow(t, rig.client); len(taken) != 0 || publishedAt(t, rig.database, event.ID) != nil || attempts != 0 || failure != nil {
					t.Fatalf("with no read of the lane the holder was given %v and the event is published %t with attempt_count %d and publish_error %s, want it kept, pending and no attempt counted",
						eventIDs(taken), publishedAt(t, rig.database, event.ID) != nil, attempts, publishFailure(failure))
				}
				dueNow(t, rig.database, event.ID)
				outbox.scan(context.Background(), unfenced{})
			}

			rig.requirePublished(t, "the event", event.ID)
			sent := []string{fmt.Sprintf("dispatch-%d", event.ID)}
			if taken := eventIDs(recv.receivedNow(t, rig.client)); !slices.Equal(taken, sent) {
				t.Fatalf("the holder was given %v, want %v", taken, sent)
			}
			if copies := eventIDs(keptCopies(t, rig.client, row.role)); !slices.Equal(copies, sent) {
				t.Fatalf("role %s's kept lane holds %v, want %v once", row.role, copies, sent)
			}
			if made := lanes.cursors.Load(); made != row.cursors {
				t.Fatalf("the outbox read the lane's cursor %d times, want %d: one look, however often the event was sent, and one read for each handover", made, row.cursors)
			}

			next := rig.laterEvent(t, "T-1", alice)
			outbox.scan(context.Background(), unfenced{})
			rig.requirePublished(t, "the next event", next.ID)
			if taken, want := eventIDs(recv.receivedNow(t, rig.client)), append(sent, fmt.Sprintf("dispatch-%d", next.ID)); !slices.Equal(taken, want) {
				t.Fatalf("the holder was given %v, want %v", taken, want)
			}
			if copies := eventIDs(keptCopies(t, rig.client, row.role)); !slices.Equal(copies, sent) {
				t.Fatalf("role %s's kept lane holds %v, want no copy of the event written once the lane was read", row.role, copies)
			}
		})
	}
}

func TestARolesKeptLaneIsReadOnceForEachHolderOfATurn(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, first, second = "kept-order-read-once", "ses_kept_order_first", "ses_kept_order_second"
	alice := model.Actor{Kind: "user", ID: "alice"}
	rig.claim(t, role, first, roleresolution.SessionEntry{SelfSubscribed: true})
	lanes := &watchedLanes{KeptLaneReader: rig.client}
	deps := rig.deps()
	deps.KeptLanes = lanes
	outbox := holding(t, deps)
	scanned := func(what string, event model.Event, reads int32) {
		t.Helper()
		outbox.scan(context.Background(), unfenced{})
		rig.requirePublished(t, what, event.ID)
		if made := lanes.cursors.Load(); made != reads {
			t.Fatalf("the outbox read the role's kept lane %d times by %s, want %d", made, what, reads)
		}
	}

	scanned("the first event", rig.routedEvent(t, "T-1", role, alice), 1)
	scanned("the same holder's next event", rig.laterEvent(t, "T-1", alice), 1)
	rig.claim(t, role, second, roleresolution.SessionEntry{SelfSubscribed: true})
	scanned("another holder's first event", rig.laterEvent(t, "T-1", alice), 2)
	if end := outbox.readPriorSends(t.Context()); end != "" {
		t.Fatalf("start the outbox's next turn: %s", end)
	}
	scanned("the next turn's first event", rig.laterEvent(t, "T-1", alice), 3)
}
