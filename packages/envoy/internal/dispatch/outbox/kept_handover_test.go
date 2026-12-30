package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
)

func dispatchIDs(events ...model.Event) []string {
	ids := make([]string, 0, len(events))
	for _, event := range events {
		ids = append(ids, fmt.Sprintf("dispatch-%d", event.ID))
	}
	return ids
}

func callersItem(role string) contracts.Envelope {
	return contracts.Envelope{
		EventID: "a-callers-copy", Topic: contracts.RoleTopicPrefix + role, Source: "agent",
		DedupeKey: "a-callers-copy", IssuedAt: fixtureTime.UnixMilli(), PayloadSummary: "a caller's publish",
	}
}

func TestANewTurnGivesTheHolderAnEarlierCopyBeforeTheNextEvent(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder, key = "kept-new-turn", "ses_kept_new_turn", "T-1"
	alice := model.Actor{Kind: "user", ID: "alice"}
	rig.silent(t, contracts.RoleTopicPrefix+role)
	claimed := make(chan error, 1)
	outbox := holding(t, rig.publisherOn(claimedUnderTheKeep(rig.client, func() {
		claimed <- rig.claimUnder(role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	})))
	subject := contracts.LegacyAgentSubject(holder)
	forwarded := func(events ...model.Event) []string {
		var ids []string
		for _, id := range dispatchIDs(events...) {
			ids = append(ids, envoybustest.ForwardMsgID(contracts.RoleForwardDedupePrefix+id, subject))
		}
		return ids
	}

	first := rig.routedEvent(t, key, role, alice)
	outbox.scan(context.Background(), unfenced{})
	if err := testwait.Receive(t, "the claim made under the keep", claimed); err != nil {
		t.Fatalf("claim role %s: %v", role, err)
	}
	rig.requirePublished(t, "the first event", first.ID)
	if stored := storedMsgIDs(t, rig.conn, subject); !slices.Equal(stored, forwarded(first)) {
		t.Fatalf("setup: the stream holds %v on %s, want the first event's handover %v", stored, subject, forwarded(first))
	}
	if end := outbox.readPriorSends(t.Context()); end != "" {
		t.Fatalf("start the outbox's next turn: %s", end)
	}
	next := rig.laterEvent(t, key, alice)
	outbox.scan(context.Background(), unfenced{})

	rig.requirePublished(t, "the next turn's event", next.ID)
	if stored := storedMsgIDs(t, rig.conn, subject); !slices.Equal(stored, forwarded(first, next)) {
		t.Fatalf("the stream holds %v on %s, want %v: the earlier copy once, then the event", stored, subject, forwarded(first, next))
	}
	if copies := eventIDs(keptCopies(t, rig.client, role)); !slices.Equal(copies, dispatchIDs(first, next)) {
		t.Fatalf("role %s's kept lane holds %v, want %v", role, copies, dispatchIDs(first, next))
	}
}

func TestTwoOwnersOfOneRoleReachItsHolderInTheLanesOrder(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "kept-two-owners", "ses_kept_two_owners"
	alice := model.Actor{Kind: "user", ID: "alice"}
	rig.silent(t, contracts.RoleTopicPrefix+role)
	recv := rig.receiver(t, holder)
	outbox := holding(t, rig.deps())
	one := rig.routedEvent(t, "T-1", role, alice)
	outbox.scan(context.Background(), unfenced{})
	rig.requirePublished(t, "the first owner's event", one.ID)
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	other := rig.routedEvent(t, "T-2", role, alice)

	outbox.scan(context.Background(), unfenced{})

	rig.requirePublished(t, "the second owner's event", other.ID)
	if taken := eventIDs(recv.receivedNow(t, rig.client)); !slices.Equal(taken, dispatchIDs(one, other)) {
		t.Fatalf("the holder was given %v, want %v", taken, dispatchIDs(one, other))
	}
	if copies := eventIDs(keptCopies(t, rig.client, role)); !slices.Equal(copies, dispatchIDs(one, other)) {
		t.Fatalf("role %s's kept lane holds %v, want %v", role, copies, dispatchIDs(one, other))
	}
}

func TestAHoldersDirectCopyWaitsForTheKeptCopiesAheadOfIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		role string
		lead func(t *testing.T, rig *roleRig, role string) envoybustest.StoredMessage
	}{
		{
			name: "behind another sender's copy", role: "kept-direct-behind-a-caller",
			lead: func(t *testing.T, rig *roleRig, role string) envoybustest.StoredMessage {
				return keepCopy(t, rig, role, callersItem(role))
			},
		},
		{
			name: "beside a walk of the lane", role: "kept-direct-beside-a-walk",
			lead: func(t *testing.T, rig *roleRig, role string) envoybustest.StoredMessage {
				walked := keepCopy(t, rig, role, keptItem(role, "900001"))
				body, err := json.Marshal(envoybustest.KeptRoleCursor{Claiming: walked.Sequence})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := rig.client.PublishCursorAt(testwait.Context(t), envoybustest.KeptRoleCursorSubject(role), body, 0); err != nil {
					t.Fatalf("claim role %s's copy at %d for a walk: %v", role, walked.Sequence, err)
				}
				return walked
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			const holder, key = "ses_kept_direct", "T-1"
			rig.silent(t, contracts.RoleTopicPrefix+row.role)
			recv := rig.receiver(t, holder)
			rig.claim(t, row.role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
			lead := row.lead(t, rig, row.role)
			outbox := holding(t, rig.deps())
			byAgent := rig.routedEvent(t, key, row.role, model.Actor{Kind: "session", ID: "ses_kept_direct_worker"})
			claimIssue(t, rig.database, key, model.Actor{Kind: "session", ID: holder})
			byPerson := rig.laterEvent(t, key, model.Actor{Kind: "user", ID: "alice"})

			outbox.scan(context.Background(), unfenced{})

			if taken := recv.receivedNow(t, rig.client); len(taken) != 0 {
				t.Fatalf("the holder was given %v while its role's kept lane holds an earlier copy that is the listener's to give, want nothing", eventIDs(taken))
			}
			for _, event := range []model.Event{byAgent, byPerson} {
				if attempts, failure, _ := eventState(t, rig.database, event.ID); publishedAt(t, rig.database, event.ID) != nil || attempts != 0 || failure != nil {
					t.Fatalf("event %d is published %t with attempt_count %d and publish_error %s, want it pending with no attempt counted",
						event.ID, publishedAt(t, rig.database, event.ID) != nil, attempts, publishFailure(failure))
				}
			}

			walkedThrough(t, rig, row.role, lead)
			dueNow(t, rig.database, byAgent.ID)
			dueNow(t, rig.database, byPerson.ID)
			outbox.scan(context.Background(), unfenced{})

			rig.requirePublished(t, "the agent's event", byAgent.ID)
			rig.requirePublished(t, "the person's event", byPerson.ID)
			if taken, want := eventIDs(recv.receivedNow(t, rig.client)), dispatchIDs(byAgent, byPerson, byPerson); !slices.Equal(taken, want) {
				t.Fatalf("the holder was given %v once the listener had passed the earlier copy, want %v: the role's copies in order, then the claimant's own", taken, want)
			}
		})
	}
}

func TestAnExpiredCopyOnTheLaneIsPassedOver(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		role string
		item func(role string) contracts.Envelope
	}{
		{name: "an outbox's copy", role: "kept-expired-own", item: func(role string) contracts.Envelope { return keptItem(role, "900001") }},
		{name: "another sender's copy", role: "kept-expired-caller", item: callersItem},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			const holder = "ses_kept_expired"
			rig.silent(t, contracts.RoleTopicPrefix+row.role)
			recv := rig.receiver(t, holder)
			expired := row.item(row.role)
			if _, err := rig.client.PublishStoredAckKeptFor(testwait.Context(t), envoybustest.KeptRoleSubject(row.role), expired,
				envoybustest.KeptMsgID(expired.DedupeKey, row.role), envoybustest.Keep{Since: time.Now().Add(-2 * time.Hour)}); err != nil {
				t.Fatalf("keep %s on role %s's lane two hours ago: %v", expired.EventID, row.role, err)
			}
			rig.claim(t, row.role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
			event := rig.routedEvent(t, "T-1", row.role, model.Actor{Kind: "user", ID: "alice"})

			holding(t, rig.deps()).scan(context.Background(), unfenced{})

			rig.requirePublished(t, "the event", event.ID)
			if taken := eventIDs(recv.receivedNow(t, rig.client)); !slices.Equal(taken, dispatchIDs(event)) {
				t.Fatalf("the holder was given %v, want %v alone: the hour of %s has ended", taken, dispatchIDs(event), expired.EventID)
			}
		})
	}
}

func TestAnEventAWalkGaveToAFormerHolderIsNotGivenToTheNextOne(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, former, next = "kept-walked-then-moved", "ses_kept_former", "ses_kept_next"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	toFormer, toNext := rig.receiver(t, former), rig.receiver(t, next)
	rig.claim(t, role, former, roleresolution.SessionEntry{SelfSubscribed: true})
	keepCopy(t, rig, role, callersItem(role))
	outbox := holding(t, rig.deps())
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox.scan(context.Background(), unfenced{})
	lane := keptLane(t, rig.client, role)
	if taken := toFormer.receivedNow(t, rig.client); len(taken) != 0 || len(lane) != 2 || publishedAt(t, rig.database, event.ID) != nil {
		t.Fatalf("setup: the former holder was given %v, the lane holds %d copies and the event is published %t, want the event kept behind the caller's copy and pending",
			eventIDs(taken), len(lane), publishedAt(t, rig.database, event.ID) != nil)
	}

	walkedThrough(t, rig, role, lane[1])
	rig.claim(t, role, next, roleresolution.SessionEntry{SelfSubscribed: true})
	dueNow(t, rig.database, event.ID)
	outbox.scan(context.Background(), unfenced{})

	rig.requirePublished(t, "the event", event.ID)
	if taken := toNext.receivedNow(t, rig.client); len(taken) != 0 {
		t.Fatalf("the role's next holder was given %v, want nothing: the walk that passed the event's copy gave it to the former one", eventIDs(taken))
	}
	if after := keptLane(t, rig.client, role); len(after) != len(lane) {
		t.Fatalf("role %s's kept lane holds %d copies after the event was sent again, want the same %d", role, len(after), len(lane))
	}
}

func TestACommentSentStraightAndThenKeptGoesUnderOneMessageID(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder, target = "kept-comment-one-id", "ses_kept_comment_one_id", "role:kept-comment-mentioned"
	alice := model.Actor{Kind: "user", ID: "alice"}
	rig.silent(t, contracts.RoleTopicPrefix+role)
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	seedIssue(t, rig.database, "T-1", new("role:"+role))
	const body = "Is the plan ready?"
	commentID := seedComment(t, rig.database, "T-1", alice, body, nil)
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: commentID, IssueKey: new("T-1"), Body: body, Mentions: []model.Mention{{Target: target, Delivery: "steer"}},
		}},
	})
	seedDelivery(t, rig.database, commentID, target, "", "failed")
	seedIntents(t, rig.database, event, commentID)
	subject := contracts.LegacyAgentSubject(holder)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	lanes := &watchedLanes{KeptLaneReader: rig.client}
	deps := rig.publisherOn(&cutForward{subject: subject, cut: stop, Publisher: rig.client})
	deps.KeptLanes = lanes
	outbox := holding(t, deps)

	outbox.scan(ctx, unfenced{})

	first := []string{envoybustest.ForwardMsgID(
		contracts.AgentSendDedupeKey(holder, model.CommentMentionIdempotencyKey(commentID, target, "steer", 1)), subject)}
	if stored := storedMsgIDs(t, rig.conn, subject); !slices.Equal(stored, first) || publishedAt(t, rig.database, event.ID) != nil || len(keptLane(t, rig.client, role)) != 0 {
		t.Fatalf("setup: the stream holds %v on %s and the comment is published %t, want %v sent straight and a comment to send again",
			stored, subject, publishedAt(t, rig.database, event.ID) != nil, first)
	}
	if end := outbox.readPriorSends(t.Context()); end != "" {
		t.Fatalf("start the outbox's next turn: %s", end)
	}
	lanes.fails.Store(1)
	dueNow(t, rig.database, event.ID)
	outbox.scan(context.Background(), unfenced{})

	rig.requirePublished(t, "the comment", event.ID)
	if copies := keptLane(t, rig.client, role); len(copies) != 1 {
		t.Fatalf("setup: role %s's kept lane holds %d copies, want the comment sent again through the lane", role, len(copies))
	}
	if stored := storedMsgIDs(t, rig.conn, subject); !slices.Equal(stored, first) {
		t.Fatalf("the stream holds %v on %s once the comment went through the lane, want the straight forward alone: %v", stored, subject, first)
	}
}

func TestAnExpiredCopyFollowsAnEarlierEventKeptAgain(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role, holder = "expiry-behind-earlier", "ses_expiry_behind_earlier"
	alice := model.Actor{Kind: "user", ID: "alice"}
	rig.silent(t, contracts.RoleTopicPrefix+role)
	recv := rig.receiver(t, holder)
	outbox := holding(t, rig.deps())
	earlier := rig.routedEvent(t, "T-1", role, alice)
	later := rig.laterEvent(t, "T-1", alice)
	outbox.scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != 2 {
		t.Fatalf("role %s's kept lane holds %d copies, want the scan's two", role, len(lane))
	}
	expire(t, rig.client, role, lane[0])
	outbox.passKeptExpiries(ctx, unfenced{})
	if again := keptLane(t, rig.client, role); len(again) != 3 {
		t.Fatalf("role %s's kept lane holds %d copies after the earlier event's hour ended, want it kept again", role, len(again))
	}
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	expire(t, rig.client, role, lane[1])
	walkedThrough(t, rig, role, lane[1])

	outbox.passKeptExpiries(ctx, unfenced{})

	if taken := eventIDs(recv.receivedNow(t, rig.client)); !slices.Equal(taken, dispatchIDs(earlier, later)) {
		t.Fatalf("the holder was given %v, want %v: the earlier event's second copy is still on the lane when the later one goes again", taken, dispatchIDs(earlier, later))
	}
	if rows := expiryRows(t, rig.database, later.ID, role); len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryKept {
		t.Fatalf("the outbox recorded %+v for the later event, want its expiry settled %s", rows, expiryKept)
	}
}

type inProcessForwards struct {
	envoybustest.Sender
	probes int
}

func (s *inProcessForwards) Request(string, contracts.Envelope, envoybustest.RequestOptions) <-chan error {
	return failedAnswer(fmt.Errorf("the stream refused the copy: %w", bus.ErrDuplicateInProcess))
}

func (s *inProcessForwards) Probe(time.Duration) error {
	s.probes++
	return nil
}

func TestAHandoverWaitsForACopyAnotherSenderIsStoring(t *testing.T) {
	t.Parallel()
	const role, session = "kept-in-process", "ses_kept_in_process"
	lanes := startKeptLanes(t)
	lanes.keep(t, role, "1")
	holder := &movingHolder{heldRoles: heldRoles{Windows: roleresolution.Windows{Now: roleRigNow}}, session: session}
	sender := &inProcessForwards{}
	handed := newKeptHandovers()

	err := handOverKept(testwait.Context(t), Deps{KeptLanes: lanes.client, RoleClaims: holder, Sessions: holder}, sender, role, keptItem(role, "1"), time.Now(), handed)

	if !errors.Is(err, errKeptCopiesAhead) || sender.probes != 0 {
		t.Fatalf("the handover ended with %v after %d probes, want errKeptCopiesAhead and no probe: the stream answered", err, sender.probes)
	}
	if seq := handed.order.of(role).handedTo(session); seq != 0 {
		t.Fatalf("the copy at %d counts as given though its forward was not stored, want it given again", seq)
	}
}

type scriptedLanes struct {
	KeptLaneReader
	cursor  func(ctx context.Context) (envoybustest.StoredKeptRoleCursor, error)
	next    error
	cursors int
}

func (l *scriptedLanes) ReadKeptRoleCursor(ctx context.Context, _ string) (envoybustest.StoredKeptRoleCursor, error) {
	l.cursors++
	return l.cursor(ctx)
}

func (l *scriptedLanes) NextKeptMessage(context.Context, string, uint64, envoybustest.KeptSearch) (envoybustest.StoredMessage, envoybustest.KeptSearch, error) {
	return envoybustest.StoredMessage{Sequence: 9}, envoybustest.KeptSearch{}, l.next
}

func TestALookDecidesForEachEventOfARole(t *testing.T) {
	t.Parallel()
	const role, holder = "kept-look", "ses_kept_look"
	passed := func(context.Context) (envoybustest.StoredKeptRoleCursor, error) {
		return envoybustest.StoredKeptRoleCursor{Cursor: envoybustest.KeptRoleCursor{Kept: 5}, Sequence: 6}, nil
	}
	for _, row := range []struct {
		name       string
		cursor     func(ctx context.Context) (envoybustest.StoredKeptRoleCursor, error)
		next       error
		took       time.Duration
		keepsSent  bool
		keepsFresh bool
		cursors    int
	}{
		{name: "a walk passed the lane", cursor: passed, next: natsgo.ErrMsgNotFound, keepsSent: true, cursors: 1},
		{name: "a copy waits past the cursor", cursor: passed, keepsSent: true, keepsFresh: true, cursors: 2},
		{
			name: "the look runs out of time",
			cursor: func(ctx context.Context) (envoybustest.StoredKeptRoleCursor, error) {
				<-ctx.Done()
				return envoybustest.StoredKeptRoleCursor{}, ctx.Err()
			},
			took: keptLookBound, keepsSent: true, keepsFresh: true, cursors: 1,
		},
		{
			name: "the stream does not return the cursor",
			cursor: func(context.Context) (envoybustest.StoredKeptRoleCursor, error) {
				return envoybustest.StoredKeptRoleCursor{}, fmt.Errorf("read the cursor: %w", bus.ErrUnreadableSubject)
			},
			cursors: 1,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				lanes := &scriptedLanes{cursor: row.cursor, next: row.next}
				deps := Deps{KeptLanes: lanes, kept: newKeptOrder()}
				look := func() (sentBefore, fresh *roleForward) {
					var batch []*batchEvent
					for index, mayBeSent := range []bool{true, false} {
						batch = append(batch, &batchEvent{
							pendingEvent: pendingEvent{owner: fmt.Sprintf("T-%d", index+1), due: true, mayBeSent: mayBeSent},
							destinationsOf: []destination{{
								subject: contracts.RoleTopicPrefix + role, role: role, forward: &roleForward{holder: holder, resolvedAt: time.Now()},
							}},
						})
					}
					keepBehindKeptCopies(t.Context(), deps, batch)
					return batch[0].destinationsOf[0].forward, batch[1].destinationsOf[0].forward
				}
				for _, took := range []time.Duration{row.took, 0} {
					began := time.Now()
					sentBefore, fresh := look()
					if waited := time.Since(began); waited != took {
						t.Errorf("the look took %s, want %s", waited, took)
					}
					if kept := sentBefore.keptFor == role; kept != row.keepsSent {
						t.Errorf("an event that may have been sent before goes through the lane %t, want %t", kept, row.keepsSent)
					}
					if kept := fresh.keptFor == role; kept != row.keepsFresh {
						t.Errorf("another owner's first send goes through the lane %t, want %t", kept, row.keepsFresh)
					}
				}
				if lanes.cursors != row.cursors {
					t.Errorf("two batches read the role's cursor %d times, want %d", lanes.cursors, row.cursors)
				}
			})
		})
	}
}
