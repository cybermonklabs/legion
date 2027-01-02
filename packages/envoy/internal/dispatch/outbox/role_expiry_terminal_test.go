package outbox

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/roleresolution"
)

func owedExpiry(t *testing.T, database *store.Store, eventID int64, role string, attempt int, sequence uint64, next *time.Duration) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, next_attempt_at)
		values ($1, $2, $3, $4, $5, now() - interval '2 hours', now() - interval '1 hour', now() + $6::interval)
	`, eventID, role, attempt, int64(sequence), fmt.Sprintf("dispatch-%d", eventID), next); err != nil {
		t.Fatalf("write an owed expiry of event %d: %v", eventID, err)
	}
}

func undeliveredCount(t *testing.T, database *store.Store, eventID int64) int {
	t.Helper()
	count := 0
	for _, comment := range undeliveredComments(t, database) {
		var named []int64
		if err := database.Pool.QueryRow(context.Background(), `
			select coalesce(array_agg(id), '{}') from events
			where strpos($1, '/' || (payload ->> 'id') || ' ') > 0
		`, comment.body).Scan(&named); err != nil {
			t.Fatalf("read which event the outbox's comment names: %v", err)
		}
		if len(named) != 1 {
			t.Fatalf("the outbox's comment names the events %v, want one:\n%s", named, comment.body)
		}
		if named[0] == eventID {
			count++
		}
	}
	return count
}

func TestAnEventWhoseKeepsAreAllRefusedEndsOnce(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-keeps-refused"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	alice := model.Actor{Kind: "user", ID: "alice"}
	both := rig.routedEvent(t, "T-1", role, alice)
	one := rig.laterEvent(t, "T-1", alice)
	holding(t, rig.deps()).scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != 2 {
		t.Fatalf("role %s's kept lane holds %d copies, want the scan's two", role, len(lane))
	}
	owedExpiry(t, rig.database, both.ID, role, 1, 999991, nil)
	owedExpiry(t, rig.database, both.ID, role, 2, 999992, nil)
	owedExpiry(t, rig.database, one.ID, role, 1, 999993, nil)
	owedExpiry(t, rig.database, one.ID, role, 2, lane[1].Sequence, new(time.Hour))

	refusing := failingKeeps{Client: rig.client, role: role, err: envoybustest.ErrRefused}
	holding(t, rig.withIssueMessages(t, rig.publisherOn(refusing))).passKeptExpiries(ctx, unfenced{})

	if comments := undeliveredCount(t, rig.database, both.ID); comments != 1 {
		t.Fatalf("event %d, whose two owed keeps were both refused, has %d undelivered comments, want one", both.ID, comments)
	}
	for _, row := range expiryRows(t, rig.database, both.ID, role) {
		if !row.settled {
			t.Fatalf("event %d's expiry of attempt %d is still owed after the event ended undelivered: %+v", both.ID, row.attempt, row)
		}
	}
	if comments := undeliveredCount(t, rig.database, one.ID); comments != 0 {
		t.Fatalf("event %d, one of whose copies is still owed a keep, has %d undelivered comments, want none", one.ID, comments)
	}
	rows := expiryRows(t, rig.database, one.ID, role)
	if len(rows) != 2 || rows[0].outcome == nil || *rows[0].outcome != expiryCarried || rows[1].settled {
		t.Fatalf("event %d's expiries are %+v, want attempt 1 carried and attempt 2 still owed", one.ID, rows)
	}
	if after := keptLane(t, rig.client, role); len(after) != 2 {
		t.Fatalf("role %s's kept lane holds %d copies, want the scan's two", role, len(after))
	}
}

type refusingCopies struct {
	*envoybustest.Client
	key string
}

func (p refusingCopies) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return refusingCopiesWindow{Sender: p.Client.WindowUntil(deadline), key: p.key}
}

type refusingCopiesWindow struct {
	envoybustest.Sender
	key string
}

func (w refusingCopiesWindow) PublishStoredAsync(subject string, item contracts.Envelope, msgID string, identity *envoybustest.KeptCopyIdentity) <-chan error {
	if strings.Contains(item.DedupeKey, w.key) {
		return answered(envoybustest.ErrRefused)
	}
	return w.Sender.PublishStoredAsync(subject, item, msgID, identity)
}

func (w refusingCopiesWindow) Request(subject string, item contracts.Envelope, opts envoybustest.RequestOptions) <-chan error {
	if strings.Contains(item.DedupeKey, w.key) {
		return answered(envoybustest.ErrRefused)
	}
	return w.Sender.Request(subject, item, opts)
}

func (p refusingCopies) PublishAutomaticEnvelope(ctx context.Context, holder, subject string, item contracts.Envelope, msgID string, keep envoybustest.Keep) (envoybustest.StoredAck, error) {
	if strings.Contains(item.DedupeKey, p.key) {
		return envoybustest.StoredAck{}, envoybustest.ErrRefused
	}
	return p.Client.PublishAutomaticEnvelope(ctx, holder, subject, item, msgID, keep)
}

func (p refusingCopies) PublishAutomaticEnvelopeUntil(ctx context.Context, holder, subject string, item contracts.Envelope, msgID string, keep envoybustest.Keep, deadline func() time.Time) (envoybustest.StoredAck, error) {
	if strings.Contains(item.DedupeKey, p.key) {
		return envoybustest.StoredAck{}, envoybustest.ErrRefused
	}
	return p.Client.PublishAutomaticEnvelopeUntil(ctx, holder, subject, item, msgID, keep, deadline)
}

func TestARefusedCopyDoesNotEndAnEventItsSiblingDelivers(t *testing.T) {
	for _, held := range []bool{true, false} {
		t.Run(fmt.Sprintf("held %v", held), func(t *testing.T) {
			ctx := context.Background()
			rig := newRoleRig(t)
			role := fmt.Sprintf("expiry-sibling-%v", held)
			rig.silent(t, contracts.RoleTopicPrefix+role)
			event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
			deps := rig.guardedDeps(t, nil)
			holding(t, deps).scan(ctx, unfenced{})
			lane := keptLane(t, rig.client, role)
			if len(lane) != 1 {
				t.Fatalf("role %s's kept lane holds %d copies, want the scan's one", role, len(lane))
			}
			const holder = "ses_expiry_sibling_holder"
			recv := rig.receiver(t, holder)
			if held {
				rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
			}
			const refusedKey = "agent.takeover.00112233445566778899aabbccddeeff"
			owedExpiry(t, rig.database, event.ID, role, 1, 999994, nil)
			owedExpiry(t, rig.database, event.ID, role, 2, lane[0].Sequence, nil)
			if _, err := rig.database.Pool.Exec(ctx, `
				update outbox_role_copy_expiries set dedupe_key = $3 where event_id = $1 and role = $2 and keep_attempt = 1
			`, event.ID, role, refusedKey); err != nil {
				t.Fatalf("give attempt 1's copy a key of its own: %v", err)
			}

			deps.Publisher = refusingCopies{Client: rig.client, key: refusedKey}
			holding(t, rig.withIssueMessages(t, deps)).passKeptExpiries(ctx, unfenced{})

			if comments := undeliveredCount(t, rig.database, event.ID); comments != 0 {
				t.Fatalf("event %d has %d undelivered comments though its sibling copy carried it on, want none", event.ID, comments)
			}
			rows := expiryRows(t, rig.database, event.ID, role)
			want := expiryKept
			if held {
				want = expiryForwarded
			}
			if len(rows) != 2 || rows[0].outcome == nil || *rows[0].outcome != expiryCarried || rows[1].outcome == nil || *rows[1].outcome != want {
				t.Fatalf("event %d's expiries are %+v, want attempt 1 carried and attempt 2 %s", event.ID, rows, want)
			}
			if held {
				if forward := handedNow(t, recv, "the sibling's forward"); forward.EventID != fmt.Sprintf("dispatch-%d", event.ID) {
					t.Fatalf("the holder took event %q, want dispatch-%d", forward.EventID, event.ID)
				}
			} else if after := keptLane(t, rig.client, role); len(after) != 2 {
				t.Fatalf("role %s's kept lane holds %d copies, want the sibling kept again", role, len(after))
			}
		})
	}
}

// The keep reached the stream and its answer did not reach the outbox, so the expiry it answers for
// stays owed. By the retry a session holds the role and is forwarded the event, or took it with its
// mention of the role, and the stored copy ends its hour after that.
func TestALostKeepsCopyEndsNothingOnceTheRoleIsOwedTheEventNoMore(t *testing.T) {
	const holder = "ses_expiry_lost_keep"
	for _, tc := range []struct {
		keep    int
		outcome string
	}{{2, expiryForwarded}, {maxRoleKeeps, expiryForwarded}, {maxRoleKeeps, expirySkipped}} {
		keep := tc.keep
		t.Run(fmt.Sprintf("keep %d, then %s", keep, tc.outcome), func(t *testing.T) {
			ctx := context.Background()
			rig := newRoleRig(t)
			role := fmt.Sprintf("expiry-lost-keep-%d-%s", keep, tc.outcome)
			rig.silent(t, contracts.RoleTopicPrefix+role)
			var event model.Event
			var mentioning string
			if tc.outcome == expirySkipped {
				event, mentioning = mentioningComment(t, rig, role, "role:"+role, holder)
			} else {
				event = rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
			}
			outbox := holding(t, rig.withIssueMessages(t, rig.guardedDeps(t, nil)))
			outbox.scan(ctx, unfenced{})
			expireUpTo(t, rig, outbox, unfenced{}, role, event.ID, keep-2)

			expire(t, rig.client, role, newestCopyOf(t, rig, role, event.ID))
			outbox.deps.Publisher = lostKeepAck(rig.client)
			outbox.passKeptExpiries(ctx, unfenced{})
			outbox.deps.Publisher = rig.client
			lane := keptLane(t, rig.client, role)
			if rows := expiryRows(t, rig.database, event.ID, role); len(lane) != keep || len(rows) != keep-1 || rows[keep-2].settled {
				t.Fatalf("after the lost answer role %s's kept lane holds %d copies and the outbox recorded %+v, want keep %d stored and the expiry before it still owed",
					role, len(lane), rows, keep)
			}

			recv := rig.receiver(t, holder)
			if mentioning != "" {
				seedDelivery(t, rig.database, mentioning, "role:"+role, holder, "sent")
			} else {
				rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
			}
			if _, err := rig.database.Pool.Exec(ctx, `
				update outbox_role_copy_expiries set next_attempt_at = now() where event_id = $1 and role = $2 and settled_at is null
			`, event.ID, role); err != nil {
				t.Fatalf("make the owed expiry's retry due: %v", err)
			}
			outbox.passKeptExpiries(ctx, unfenced{})
			if tc.outcome == expiryForwarded {
				handedNow(t, recv, "the retry of the lost keep with the role claimed")
			}

			expire(t, rig.client, role, lane[keep-1])
			outbox.passKeptExpiries(ctx, unfenced{})

			rows := expiryRows(t, rig.database, event.ID, role)
			if len(rows) != keep-1 || rows[keep-2].outcome == nil || *rows[keep-2].outcome != tc.outcome {
				t.Errorf("the outbox recorded %+v, want no expiry after the one settled %s", rows, tc.outcome)
			}
			if comments := undeliveredRecords(t, rig.database, "T-1"); len(comments) != 0 {
				t.Errorf("T-1 holds the undelivered comments %+v, want none: the role is owed the event no more", comments)
			}
			if after := keptLane(t, rig.client, role); len(after) != keep {
				t.Errorf("role %s's kept lane holds %d copies, want the %d from before the retry", role, len(after), keep)
			}
		})
	}
}

func TestATakeoversCopyIsRecordedThoughTheFormerHolderHadTheEvent(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role, holder = "expiry-taken-over", "ses_expiry_taken_over"
	outbox := holding(t, rig.guardedDeps(t, nil))
	event := expiredOnce(t, rig, outbox, role)
	recv := rig.receiver(t, holder)
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	outbox.passKeptExpiries(ctx, unfenced{})
	handedNow(t, recv, "the expired copy with the role claimed")

	taken := envelopeOf(t, keptLane(t, rig.client, role)[0])
	taken.DedupeKey = "agent.takeover.fedcba9876543210fedcba9876543210"
	if err := rig.client.PublishStoredAs(ctx, envoybustest.KeptRoleSubject(role), taken, "takeover-after-forward"); err != nil {
		t.Fatalf("store the takeover's copy: %v", err)
	}
	expire(t, rig.client, role, keptLane(t, rig.client, role)[1])
	outbox.passKeptExpiries(ctx, unfenced{})

	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 2 || rows[0].outcome == nil || *rows[0].outcome != expiryForwarded || rows[1].attempt != 2 {
		t.Fatalf("the outbox recorded %+v, want the first copy's expiry %s and the takeover copy's as attempt 2", rows, expiryForwarded)
	}
}

func TestATakeoversCopyUnderAMentionsKeyIsKeptAgainAndEndsInOneComment(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role, holder = "expiry-mention-taken-over", "ses_expiry_mention_taken_over"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	recv := rig.receiver(t, holder)
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	outbox := holding(t, rig.withIssueMessages(t, rig.guardedDeps(t, nil)))
	outbox.scan(ctx, unfenced{})
	taken := handedNow(t, recv, "the event for the role's holder")
	rig.release(t, role, holder)

	const frame = 7
	const key = envoybustest.PublishDedupePrefix + "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4c:role:" + role + ":steer"
	taken.DedupeKey = envoybustest.TakenFrameDedupeKey(key, "dispatch", frame)
	identity := envoybustest.KeptCopyIdentity{Key: key, Role: role, Frame: frame}
	if err := rig.client.PublishStoredAs(ctx, envoybustest.KeptRoleSubject(role), taken, identity.LogicalID()); err != nil {
		t.Fatalf("store the takeover's copy: %v", err)
	}
	expireUpTo(t, rig, outbox, unfenced{}, role, event.ID, maxRoleKeeps)

	lane := keptLane(t, rig.client, role)
	if len(lane) != maxRoleKeeps {
		t.Fatalf("role %s's kept lane holds %d copies of the event, want %d", role, len(lane), maxRoleKeeps)
	}
	for _, stored := range lane {
		if got := envelopeOf(t, stored); got.DedupeKey != taken.DedupeKey {
			t.Errorf("the copy at %d is kept under %q, want the takeover's key %q", stored.Sequence, got.DedupeKey, taken.DedupeKey)
		}
	}
	if comments := undeliveredRecords(t, rig.database, "T-1"); len(comments) != 1 {
		t.Fatalf("T-1 holds the undelivered comments %+v after the third keep ended, want one", comments)
	}
}

func TestAFullExpiryPassRunsAgainBeforeTheOutboxWaits(t *testing.T) {
	rig := newRoleRig(t)
	const role, holder = "expiry-full-pass", "ses_expiry_full_pass"
	// The holder wrote the events itself, so the pass settles each expiry and sends nothing.
	written := routedEvents(t, rig.database, rig.broker, "T-1", role, model.Actor{Kind: "session", ID: holder}, batchSize+1)
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	for index, event := range written {
		owedExpiry(t, rig.database, event.ID, role, 1, uint64(900_000+index), nil)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `update event_delivery_state set published_at = now()`); err != nil {
		t.Fatalf("mark the events published: %v", err)
	}
	outbox := New(rig.deps())
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	hold, _ := outbox.tryHold(ctx)
	if hold == nil {
		t.Fatal("the outbox did not take the publisher hold")
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	owed := make(chan int, 1)
	setBeforeServeWait(t, outbox, func() {
		var count int
		if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from outbox_role_copy_expiries where settled_at is null`).Scan(&count); err != nil {
			t.Errorf("count the expiries still owed: %v", err)
		}
		select {
		case owed <- count:
		default:
		}
		stop()
	})

	outbox.serve(ctx, hold, nil)

	if left := <-owed; left != 0 {
		t.Fatalf("the outbox waited with %d of %d due expiries still owed, want a pass that filled its claim to run again at once", left, len(written))
	}
}
