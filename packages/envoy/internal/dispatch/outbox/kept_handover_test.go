package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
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

func takeoversItem(role string) contracts.Envelope {
	item := keptItem(role, "900001")
	item.DedupeKey = "agent.takeover.0123456789abcdef0123456789abcdef"
	return item
}

func keepAs(t *testing.T, rig *roleRig, role string, item contracts.Envelope, msgID string, keep envoybustest.Keep) envoybustest.StoredMessage {
	t.Helper()
	ctx := testwait.Context(t)
	ack, err := rig.client.PublishStoredAckKeptFor(ctx, envoybustest.KeptRoleSubject(role), item, msgID, keep)
	if err != nil {
		t.Fatalf("keep %s on role %s's lane: %v", item.EventID, role, err)
	}
	stored, err := rig.client.NextStoredMessage(ctx, envoybustest.KeptRoleSubject(role), ack.Sequence)
	if err != nil || stored.Sequence != ack.Sequence {
		t.Fatalf("read role %s's kept copy at %d back: sequence %d, %v", role, ack.Sequence, stored.Sequence, err)
	}
	return stored
}

func (r *roleRig) agentsEvent(t *testing.T, key string) model.Event {
	t.Helper()
	event := appendEvent(t, r.database, r.broker, model.Event{
		IssueKey: new(key), Type: "child.status", Actor: model.Actor{Kind: "session", ID: "ses_kept_worker"},
		Payload: map[string]any{"child": "T-9", "status": "done"},
	})
	if !event.Notify {
		t.Fatalf("%s does not notify: such an event takes no role route and proves nothing", event.Type)
	}
	return event
}

type refusedForwards struct {
	Publisher
	refusal func(subject string, item contracts.Envelope) error
}

func (p *refusedForwards) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return refusedForwardsWindow{Sender: p.Publisher.WindowUntil(deadline), refusal: p.refusal}
}

type refusedForwardsWindow struct {
	envoybustest.Sender
	refusal func(subject string, item contracts.Envelope) error
}

func (w refusedForwardsWindow) Request(subject string, item contracts.Envelope, opts envoybustest.RequestOptions) <-chan error {
	if err := w.refusal(subject, item); err != nil {
		return failedAnswer(err)
	}
	return w.Sender.Request(subject, item, opts)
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

func TestTwoOwnersWhoseHandoversMeetAreSentInOneScan(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "kept-owners-meet", "ses_kept_owners_meet"
	alice := model.Actor{Kind: "user", ID: "alice"}
	rig.silent(t, contracts.RoleTopicPrefix+role)
	subject := contracts.LegacyAgentSubject(holder)
	var forwards atomic.Int32
	deps := rig.publisherOn(&refusedForwards{Publisher: rig.client, refusal: func(to string, _ contracts.Envelope) error {
		if to == subject && forwards.Add(1) == 2 {
			return fmt.Errorf("the stream refused the copy: %w", bus.ErrDuplicateInProcess)
		}
		return nil
	}})
	timers := clocktest.New(time.Time{})
	deps.Clock = timers
	outbox := holding(t, deps)
	first := rig.routedEvent(t, "T-1", role, alice)
	outbox.scan(context.Background(), unfenced{})
	rig.requirePublished(t, "the event kept while no session held the role", first.ID)
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	one, other := rig.routedEvent(t, "T-2", role, alice), rig.routedEvent(t, "T-3", role, alice)
	paused := timers.Now().Add(keptHandoverPause)
	scanned := make(chan struct{})
	go func() {
		defer close(scanned)
		outbox.scan(context.Background(), unfenced{})
	}()
	timers.AwaitArmedAt(t, "the pause of a handover whose copy the stream is still storing", paused)
	timers.Set(paused)
	testwait.Receive(t, "the end of the scan", scanned)

	rig.requirePublished(t, "one owner's event", one.ID)
	rig.requirePublished(t, "the other owner's event", other.ID)
	lane := eventIDs(keptCopies(t, rig.client, role))
	if len(lane) != 3 || lane[0] != dispatchIDs(first)[0] {
		t.Fatalf("role %s's kept lane holds %v, want %v and then both owners' events", role, lane, dispatchIDs(first))
	}
	var inOrder []string
	for _, id := range lane {
		inOrder = append(inOrder, envoybustest.ForwardMsgID(contracts.RoleForwardDedupePrefix+id, subject))
	}
	if stored := storedMsgIDs(t, rig.conn, subject); !slices.Equal(stored, inOrder) {
		t.Fatalf("the stream holds %v on %s, want the lane's copies in its order, each once: %v", stored, subject, inOrder)
	}
}

type immediatePauses struct{ clock.Clock }

func (immediatePauses) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

func TestAHoldersDirectCopyWaitsForTheKeptCopiesAheadOfIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		role string
		lead func(t *testing.T, rig *roleRig, role string) envoybustest.StoredMessage
	}{
		{
			name: "behind a takeover's copy", role: "kept-direct-behind-a-takeover",
			lead: func(t *testing.T, rig *roleRig, role string) envoybustest.StoredMessage {
				return keepAs(t, rig, role, takeoversItem(role), "a-takeovers-copy", envoybustest.Keep{})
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
			deps := rig.deps()
			deps.Clock = immediatePauses{clock.Real()}
			outbox := holding(t, deps)
			seedIssue(t, rig.database, key, new("role:"+row.role))
			claimIssue(t, rig.database, key, model.Actor{Kind: "session", ID: holder})
			byAgent := rig.agentsEvent(t, key)
			byPerson := rig.laterEvent(t, key, model.Actor{Kind: "user", ID: "alice"})

			outbox.scan(context.Background(), unfenced{})

			if copies, want := eventIDs(keptCopies(t, rig.client, row.role)), append([]string{envelopeOf(t, lead).EventID}, dispatchIDs(byAgent)...); !slices.Equal(copies, want) {
				t.Fatalf("role %s's kept lane holds %v, want %v: the agent's event kept behind the earlier copy", row.role, copies, want)
			}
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

func TestACopyOfAnotherSourceHoldsNoEvent(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder, key = "kept-past-a-caller", "ses_kept_past_a_caller", "T-1"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	recv := rig.receiver(t, holder)
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	caller := keepCopy(t, rig, role, callersItem(role))
	outbox := holding(t, rig.deps())
	seedIssue(t, rig.database, key, new("role:"+role))
	claimIssue(t, rig.database, key, model.Actor{Kind: "session", ID: holder})
	byAgent := rig.agentsEvent(t, key)
	byPerson := rig.laterEvent(t, key, model.Actor{Kind: "user", ID: "alice"})

	outbox.scan(context.Background(), unfenced{})

	rig.requirePublished(t, "the agent's event", byAgent.ID)
	rig.requirePublished(t, "the person's event", byPerson.ID)
	if taken, want := eventIDs(recv.receivedNow(t, rig.client)), dispatchIDs(byAgent, byPerson, byPerson); !slices.Equal(taken, want) {
		t.Fatalf("the holder was given %v, want %v: the role's copies in order, then the claimant's own, and the caller's copy left to the listener", taken, want)
	}
	cursor, err := rig.client.ReadKeptRoleCursor(testwait.Context(t), role)
	if err != nil {
		t.Fatalf("read role %s's drain cursor: %v", role, err)
	}
	if lane := keptLane(t, rig.client, role); cursor.Sequence != 0 || len(lane) == 0 || lane[0].Sequence != caller.Sequence {
		t.Fatalf("the drain cursor is %+v and role %s's kept lane holds %d copies, want no cursor and the caller's copy at %d first, where the listener's walk starts",
			cursor, role, len(lane), caller.Sequence)
	}
}

func TestACommentForALiveHolderWaitsOnlyForAMentionThatCanNameIt(t *testing.T) {
	t.Parallel()
	const holder, other = "ses_kept_comment_holder", "ses_kept_comment_other"
	for _, row := range []struct {
		name      string
		role      string
		mentioned string
		waits     bool
	}{
		{name: "another session's mention is pending", role: "kept-comment-others-mention", mentioned: other},
		{name: "the holder's own mention is pending", role: "kept-comment-own-mention", mentioned: holder, waits: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			alice := model.Actor{Kind: "user", ID: "alice"}
			rig.silent(t, contracts.RoleTopicPrefix+row.role)
			recv := rig.receiver(t, holder)
			rig.claim(t, row.role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
			seedIssue(t, rig.database, "T-1", new("role:"+row.role))
			const body = "Is the plan ready?"
			commentID := seedComment(t, rig.database, "T-1", alice, body, nil)
			comment := appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
				Payload: model.CommentEventPayload{Comment: model.Comment{
					ID: commentID, IssueKey: new("T-1"), Body: body, Mentions: mentionOf(row.mentioned),
				}},
			})
			seedRetriedDelivery(t, rig.database, commentID, "session:"+row.mentioned, row.mentioned)
			seedIntents(t, rig.database, comment, commentID)
			later := rig.laterEvent(t, "T-1", alice)
			lanes := &watchedLanes{KeptLaneReader: rig.client}
			lanes.fails.Store(1)
			deps := rig.deps()
			deps.KeptLanes = lanes

			holding(t, deps).scan(context.Background(), unfenced{})

			taken := eventIDs(recv.receivedNow(t, rig.client))
			if row.waits {
				attempts, failure, _ := eventState(t, rig.database, comment.ID)
				if len(taken) != 0 || publishedAt(t, rig.database, comment.ID) != nil || attempts != 0 || failure != nil {
					t.Fatalf("the holder was given %v and the comment is published %t with attempt_count %d and publish_error %s, want it to wait for the holder's own mention with no attempt counted",
						taken, publishedAt(t, rig.database, comment.ID) != nil, attempts, publishFailure(failure))
				}
				return
			}
			rig.requirePublished(t, "the comment", comment.ID)
			rig.requirePublished(t, "the later event", later.ID)
			if want := dispatchIDs(comment, later); !slices.Equal(taken, want) {
				t.Fatalf("the holder was given %v, want %v: no mention that is pending can name it", taken, want)
			}
			if copies := eventIDs(keptCopies(t, rig.client, row.role)); !slices.Contains(copies, dispatchIDs(comment)[0]) {
				t.Fatalf("role %s's kept lane holds %v, want the comment too: the look failed, so it goes through the lane", row.role, copies)
			}
		})
	}
}

type damagedLane struct{ KeptLaneReader }

func (damagedLane) NextKeptMessage(_ context.Context, _ string, _ uint64, searched envoybustest.KeptSearch) (envoybustest.StoredMessage, envoybustest.KeptSearch, error) {
	return envoybustest.StoredMessage{}, searched, fmt.Errorf("read the lane's newest copy: %w", bus.ErrUnreadableSubject)
}

func TestAnEventWhoseKeptCopyCannotBeReadIsGivenItself(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "kept-damaged", "ses_kept_damaged"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	recv := rig.receiver(t, holder)
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	deps := rig.deps()
	deps.KeptLanes = damagedLane{KeptLaneReader: rig.client}

	holding(t, deps).scan(context.Background(), unfenced{})

	if copies := eventIDs(keptCopies(t, rig.client, role)); !slices.Equal(copies, dispatchIDs(event)) {
		t.Fatalf("setup: role %s's kept lane holds %v, want %v", role, copies, dispatchIDs(event))
	}
	rig.requirePublished(t, "the event", event.ID)
	taken := recv.receivedNow(t, rig.client)
	if !slices.Equal(eventIDs(taken), dispatchIDs(event)) || taken[0].KeptAt == nil {
		t.Fatalf("the holder was given %v, want %v once, with the time of its keep", eventIDs(taken), dispatchIDs(event))
	}
	subject := contracts.LegacyAgentSubject(holder)
	drains := []string{envoybustest.ForwardMsgID(contracts.RoleForwardDedupePrefix+dispatchIDs(event)[0], subject)}
	if stored := storedMsgIDs(t, rig.conn, subject); !slices.Equal(stored, drains) {
		t.Fatalf("the stream holds %v on %s, want %v, the id that the drain's forward of the copy would carry", stored, subject, drains)
	}
}

func TestAnEventWhoseCopyIsTooLargeToForwardIsGivenWithItsPayloadLeftOut(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder, key = "kept-too-large", "ses_kept_too_large", "T-1"
	alice := model.Actor{Kind: "user", ID: "alice"}
	rig.silent(t, contracts.RoleTopicPrefix+role)
	subject := contracts.LegacyAgentSubject(holder)
	recv := rig.receiver(t, holder)
	const omitted = `"payload_omitted":true`
	var large model.Event
	var storing atomic.Bool
	deps, registry := countingRefusals(rig.publisherOn(&refusedForwards{Publisher: rig.client, refusal: func(_ string, item contracts.Envelope) error {
		switch {
		case item.EventID != dispatchIDs(large)[0]:
			return nil
		case !strings.Contains(item.Payload, omitted):
			return fmt.Errorf("%w: past the max payload", envoybustest.ErrTooLarge)
		case !storing.Swap(true):
			return fmt.Errorf("the stream refused the copy: %w", bus.ErrDuplicateInProcess)
		}
		return nil
	}}))
	outbox := holding(t, deps)
	older := rig.routedEvent(t, key, role, alice)
	outbox.scan(context.Background(), unfenced{})
	rig.requirePublished(t, "the event kept while no session held the role", older.ID)
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	large = rig.laterEvent(t, key, alice)
	later := rig.laterEvent(t, key, alice)

	outbox.scan(context.Background(), unfenced{})

	rig.requirePublished(t, "the event whose copy is too large to forward", large.ID)
	rig.requirePublished(t, "the later event", later.ID)
	taken := recv.receivedNow(t, rig.client)
	if !slices.Equal(eventIDs(taken), dispatchIDs(older, large, later)) {
		t.Fatalf("the holder was given %v, want %v", eventIDs(taken), dispatchIDs(older, large, later))
	}
	for index, item := range taken {
		if left := strings.Contains(item.Payload, omitted); left != (index == 1) {
			t.Fatalf("the holder's copy of %s is %s, want the payload left out of %s alone", item.EventID, item.Payload, dispatchIDs(large)[0])
		}
	}

	lane := keptLane(t, rig.client, role)
	if len(lane) != 3 || envelopeOf(t, lane[1]).EventID != dispatchIDs(large)[0] {
		t.Fatalf("setup: role %s's kept lane holds %v, want %v", role, eventIDs(keptCopies(t, rig.client, role)), dispatchIDs(older, large, later))
	}
	stored := storedMsgIDs(t, rig.conn, subject)
	expire(t, rig.client, role, lane[1])
	walkedThrough(t, rig, role, lane[2])
	outbox.passKeptExpiries(context.Background(), unfenced{})

	if rows := expiryRows(t, rig.database, large.ID, role); len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryForwarded {
		t.Fatalf("the outbox recorded %+v once a walk had ended the copy too, want its expiry settled %s", rows, expiryForwarded)
	}
	if again := storedMsgIDs(t, rig.conn, subject); !slices.Equal(again, stored) {
		t.Fatalf("the stream holds %v on %s once a walk had ended the copy too, want the same %v", again, subject, stored)
	}
	if refused := metricValue(t, registry, `envoy_dispatch_outbox_publish_failures_total{reason="refused"}`); refused != 1 {
		t.Fatalf("the outbox counted %v refusals of a copy that its handover sent twice and its expiry pass once more, want 1", refused)
	}
}

func TestAPendingEventWhoseCopyAWalkEndedReachesItsHolderOnce(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "kept-ended-while-pending", "ses_kept_ended_while_pending"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	subject := contracts.LegacyAgentSubject(holder)
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	keepAs(t, rig, role, takeoversItem(role), "a-takeovers-copy", envoybustest.Keep{})
	outbox := holding(t, rig.deps())
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox.scan(context.Background(), unfenced{})
	lane := keptLane(t, rig.client, role)
	if stored := storedMsgIDs(t, rig.conn, subject); len(stored) != 0 || len(lane) != 2 || publishedAt(t, rig.database, event.ID) != nil {
		t.Fatalf("setup: the stream holds %v on %s, the lane holds %d copies and the event is published %t, want the event kept behind the takeover's copy and pending",
			stored, subject, len(lane), publishedAt(t, rig.database, event.ID) != nil)
	}

	expire(t, rig.client, role, lane[1])
	walkedThrough(t, rig, role, lane[1])
	outbox.passKeptExpiries(context.Background(), unfenced{})
	dueNow(t, rig.database, event.ID)
	outbox.scan(context.Background(), unfenced{})

	rig.requirePublished(t, "the event", event.ID)
	want := []string{envoybustest.ForwardMsgID(contracts.RoleForwardDedupePrefix+dispatchIDs(event)[0], subject)}
	if stored := storedMsgIDs(t, rig.conn, subject); !slices.Equal(stored, want) {
		t.Fatalf("the stream holds %v on %s, want %v: the walk ended the event's copy and gave the holder nothing", stored, subject, want)
	}
}

func TestACommentWhoseCopyAWalkEndedWaitsForNoMentionOfAnotherSession(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder, other = "kept-ended-others-mention", "ses_kept_ended_holder", "ses_kept_ended_other"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	subject := contracts.LegacyAgentSubject(holder)
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	keepAs(t, rig, role, takeoversItem(role), "a-takeovers-copy", envoybustest.Keep{})
	outbox := holding(t, rig.deps())
	comment, commentID := mentioningComment(t, rig, role, "session:"+other, other)
	outbox.scan(context.Background(), unfenced{})
	lane := keptLane(t, rig.client, role)
	if stored := storedMsgIDs(t, rig.conn, subject); len(stored) != 0 || len(lane) != 2 || publishedAt(t, rig.database, comment.ID) != nil {
		t.Fatalf("setup: the stream holds %v on %s, the lane holds %d copies and the comment is published %t, want the comment kept behind the takeover's copy and pending",
			stored, subject, len(lane), publishedAt(t, rig.database, comment.ID) != nil)
	}
	seedDelivery(t, rig.database, commentID, "session:"+other, other, "pending")
	expire(t, rig.client, role, lane[1])
	walkedThrough(t, rig, role, lane[1])

	outbox.passKeptExpiries(context.Background(), unfenced{})

	want := []string{envoybustest.ForwardMsgID(contracts.RoleForwardDedupePrefix+dispatchIDs(comment)[0], subject)}
	if stored := storedMsgIDs(t, rig.conn, subject); !slices.Equal(stored, want) {
		t.Fatalf("the stream holds %v on %s, want %v: the mention that is pending can only name another session", stored, subject, want)
	}
	if rows := expiryRows(t, rig.database, comment.ID, role); len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryForwarded {
		t.Fatalf("the outbox recorded %+v, want the comment's expiry settled %s", rows, expiryForwarded)
	}
}

type lostCursor struct {
	KeptLaneReader
	first error
	reads atomic.Int32
}

func (l *lostCursor) ReadKeptRoleCursor(ctx context.Context, role string) (envoybustest.StoredKeptRoleCursor, error) {
	switch {
	case l.reads.Add(1) > 1:
		return envoybustest.StoredKeptRoleCursor{}, fmt.Errorf("read the cursor: %w", bus.ErrUnreadableSubject)
	case l.first != nil:
		return envoybustest.StoredKeptRoleCursor{}, l.first
	}
	return l.KeptLaneReader.ReadKeptRoleCursor(ctx, role)
}

func TestAnEventGoesStraightOnceAHandoverFindsTheCursorUnreadable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		role string
		look error
	}{
		{name: "the look read the cursor", role: "kept-cursor-lost-after-look"},
		{name: "the look failed", role: "kept-cursor-lost-unread", look: errors.New("the lane's cursor was not read")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			const holder = "ses_kept_cursor_lost"
			alice := model.Actor{Kind: "user", ID: "alice"}
			rig.silent(t, contracts.RoleTopicPrefix+row.role)
			recv := rig.receiver(t, holder)
			lanes := &lostCursor{KeptLaneReader: rig.client, first: row.look}
			deps := rig.deps()
			deps.KeptLanes = lanes
			outbox := holding(t, deps)
			kept := rig.routedEvent(t, "T-1", row.role, alice)
			outbox.scan(context.Background(), unfenced{})
			rig.requirePublished(t, "the event kept while no session held the role", kept.ID)
			rig.claim(t, row.role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
			event := rig.routedEvent(t, "T-2", row.role, alice)

			outbox.scan(context.Background(), unfenced{})

			attempts, failure, _ := eventState(t, rig.database, event.ID)
			if taken := recv.receivedNow(t, rig.client); len(taken) != 0 || publishedAt(t, rig.database, event.ID) != nil || attempts != 0 || failure != nil {
				t.Fatalf("the holder was given %v and the event is published %t with attempt_count %d and publish_error %s, want it pending with no attempt counted",
					eventIDs(taken), publishedAt(t, rig.database, event.ID) != nil, attempts, publishFailure(failure))
			}
			dueNow(t, rig.database, event.ID)
			outbox.scan(context.Background(), unfenced{})

			rig.requirePublished(t, "the event", event.ID)
			if taken := eventIDs(recv.receivedNow(t, rig.client)); !slices.Equal(taken, dispatchIDs(event)) {
				t.Fatalf("the holder was given %v, want %v: no walk can pass a lane whose cursor cannot be read", taken, dispatchIDs(event))
			}
			if reads := lanes.reads.Load(); reads != 2 {
				t.Fatalf("the outbox read the cursor %d times, want 2: the look's read and the handover's", reads)
			}
		})
	}
}

func TestAnExpiredCopyOnTheLaneIsPassedOver(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		role  string
		item  func(role string) contracts.Envelope
		msgID func(key, role string) string
	}{
		{
			name: "an outbox's copy", role: "kept-expired-own", msgID: envoybustest.KeptMsgID,
			item: func(role string) contracts.Envelope { return keptItem(role, "900001") },
		},
		{
			name: "a takeover's copy", role: "kept-expired-takeover", item: takeoversItem,
			msgID: func(string, string) string { return "a-takeovers-copy" },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			const holder = "ses_kept_expired"
			rig.silent(t, contracts.RoleTopicPrefix+row.role)
			recv := rig.receiver(t, holder)
			expired := row.item(row.role)
			keepAs(t, rig, row.role, expired, row.msgID(expired.DedupeKey, row.role), envoybustest.Keep{Since: time.Now().Add(-2 * time.Hour)})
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
	keepAs(t, rig, role, takeoversItem(role), "a-takeovers-copy", envoybustest.Keep{})
	outbox := holding(t, rig.deps())
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox.scan(context.Background(), unfenced{})
	lane := keptLane(t, rig.client, role)
	if taken := toFormer.receivedNow(t, rig.client); len(taken) != 0 || len(lane) != 2 || publishedAt(t, rig.database, event.ID) != nil {
		t.Fatalf("setup: the former holder was given %v, the lane holds %d copies and the event is published %t, want the event kept behind the takeover's copy and pending",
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
	refusals int
	given    []string
	probes   int
}

func (s *inProcessForwards) Request(_ string, item contracts.Envelope, _ envoybustest.RequestOptions) <-chan error {
	if s.refusals > 0 {
		s.refusals--
		return failedAnswer(fmt.Errorf("the stream refused the copy: %w", bus.ErrDuplicateInProcess))
	}
	s.given = append(s.given, item.EventID)
	return failedAnswer(nil)
}

func (s *inProcessForwards) Probe(time.Duration) error {
	s.probes++
	return nil
}

type claimedLane struct {
	KeptLaneReader
	claims int
	copied []byte
}

func (l *claimedLane) ReadKeptRoleCursor(context.Context, string) (envoybustest.StoredKeptRoleCursor, error) {
	if l.claims == 0 {
		return envoybustest.StoredKeptRoleCursor{}, nil
	}
	l.claims--
	return envoybustest.StoredKeptRoleCursor{Cursor: envoybustest.KeptRoleCursor{Claiming: 1}, Sequence: 2, Written: time.Now()}, nil
}

func (l *claimedLane) NextKeptMessage(context.Context, string, uint64, envoybustest.KeptSearch) (envoybustest.StoredMessage, envoybustest.KeptSearch, error) {
	return envoybustest.StoredMessage{Sequence: 1, Data: l.copied, Time: time.Now()}, envoybustest.KeptSearch{}, nil
}

func TestAHandoverWaitsForACopyAnotherSenderIsStoring(t *testing.T) {
	t.Parallel()
	const role, session, always = "kept-in-process", "ses_kept_in_process", 1000
	for _, row := range []struct {
		name             string
		refusals, claims int
		took             time.Duration
		given            []string
	}{
		{name: "the other send ends", refusals: 3, took: 3 * keptHandoverPause, given: []string{"1"}},
		{name: "the other send does not end", refusals: always, took: keptHandoverBound},
		{name: "a walk ends its claim", claims: 3, took: 3 * keptHandoverPause, given: []string{"1"}},
		{name: "a walk keeps its claim", claims: always, took: keptClaimPauses},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				copied, err := json.Marshal(keptItem(role, "1"))
				if err != nil {
					t.Fatal(err)
				}
				lane := &claimedLane{claims: row.claims, copied: copied}
				holder := &movingHolder{heldRoles: heldRoles{Windows: roleresolution.Windows{Now: time.Now}}, session: session}
				sender := &inProcessForwards{refusals: row.refusals}
				handed := newKeptHandovers()
				began := time.Now()

				err = handOverKept(t.Context(), Deps{KeptLanes: lane, RoleClaims: holder, Sessions: holder}, sender, role, keptItem(role, "1"), began, handed)

				if took := time.Since(began); took != row.took {
					t.Errorf("the handover took %s, want %s", took, row.took)
				}
				if ahead := errors.Is(err, errKeptCopiesAhead); ahead != (row.given == nil) || !ahead && err != nil {
					t.Errorf("the handover ended with %v, want errKeptCopiesAhead only where the holder was not given the copy", err)
				}
				if !slices.Equal(sender.given, row.given) || sender.probes != 0 {
					t.Errorf("the holder was given %v after %d probes, want %v and no probe: the stream answered", sender.given, sender.probes, row.given)
				}
				if seq := handed.order.of(role).handedTo(session); seq != uint64(len(row.given)) {
					t.Errorf("the holder counts as given the lane up to %d, want %d", seq, len(row.given))
				}
			})
		})
	}
}

type writtenLane struct {
	KeptLaneReader
	copies []contracts.Envelope
}

func (writtenLane) ReadKeptRoleCursor(context.Context, string) (envoybustest.StoredKeptRoleCursor, error) {
	return envoybustest.StoredKeptRoleCursor{}, nil
}

func (l writtenLane) NextKeptMessage(_ context.Context, _ string, after uint64, searched envoybustest.KeptSearch) (envoybustest.StoredMessage, envoybustest.KeptSearch, error) {
	if after >= uint64(len(l.copies)) {
		return envoybustest.StoredMessage{}, searched, natsgo.ErrMsgNotFound
	}
	item := l.copies[after]
	data, err := json.Marshal(item)
	role := strings.TrimPrefix(item.Topic, contracts.RoleTopicPrefix)
	return envoybustest.StoredMessage{
		Sequence: after + 1, MsgID: envoybustest.KeptMsgID(item.DedupeKey, role), Data: data, Time: time.Now(),
	}, searched, err
}

type storingForwards struct {
	envoybustest.Sender
	slow    string
	takes   time.Duration
	mu      sync.Mutex
	storing bool
	given   []string
}

func (s *storingForwards) Request(_ string, item contracts.Envelope, _ envoybustest.RequestOptions) <-chan error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case slices.Contains(s.given, item.EventID):
		return failedAnswer(nil)
	case item.EventID != s.slow:
		s.given = append(s.given, item.EventID)
		return failedAnswer(nil)
	case s.storing:
		return failedAnswer(fmt.Errorf("the stream refused the copy: %w", bus.ErrDuplicateInProcess))
	}
	s.storing = true
	stored := make(chan error, 1)
	time.AfterFunc(s.takes, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.given, s.storing = append(s.given, item.EventID), false
		stored <- nil
	})
	return stored
}

func TestEveryOwnerOfARoleIsSentWithinTheBoundOfItsHandovers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const role, session, owners = "kept-many-owners", "ses_kept_many_owners", batchSize
		var lane writtenLane
		var events []string
		for index := range owners + 1 {
			events = append(events, fmt.Sprint(index+1))
			lane.copies = append(lane.copies, keptItem(role, events[index]))
		}
		holder := &movingHolder{heldRoles: heldRoles{Windows: roleresolution.Windows{Now: time.Now}}, session: session}
		sender := &storingForwards{slow: events[0], takes: keptHandoverPause * 3 / 2}
		deps := Deps{KeptLanes: lane, RoleClaims: holder, Sessions: holder}
		handed := newKeptHandovers()
		ended := make([]error, owners)
		began := time.Now()

		var handovers sync.WaitGroup
		for index := range ended {
			handovers.Go(func() {
				ended[index] = handOverKept(t.Context(), deps, sender, role, lane.copies[index+1], began, handed)
			})
		}
		handovers.Wait()

		if err := errors.Join(ended...); err != nil {
			t.Errorf("the handovers of %d owners ended with %v, want each owner's event given", owners, err)
		}
		if took := time.Since(began); took != 2*keptHandoverPause {
			t.Errorf("the handovers of %d owners took %s, want the %s of the two pauses that the lane's first copy costs", owners, took, 2*keptHandoverPause)
		}
		if !slices.Equal(sender.given, events) {
			t.Errorf("the holder was given %v, want the lane's copies in its order: %v", sender.given, events)
		}
	})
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
