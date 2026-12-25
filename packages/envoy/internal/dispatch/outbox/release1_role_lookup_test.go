package outbox

import (
	"context"
	"errors"
	"maps"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	envoystore "github.com/sjawhar/envoy/internal/store"
)

type laterRoleLookup struct {
	standInRoles
	failing bool
}

func (r *laterRoleLookup) RoleClaim(ctx context.Context, role string) (envoystore.RoleClaim, error) {
	if r.failing && role == laterHeldRole {
		return envoystore.RoleClaim{}, errors.New("the role claim store is unavailable")
	}
	return r.standInRoles.RoleClaim(ctx, role)
}

func TestALaterReleasesRoleLookupAndOwnershipBoundaries(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"intent copy", "legacy copy", "fallback role forward"} {
		t.Run("a later-release role lookup failure retries the "+path, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newRelayRig(t, newStandInListener(t, nil, map[string]string{
				laterHeldRole: laterPaired, "later-lookup-route": laterHeld,
			}))
			db := rig.database
			laterExec(t, db, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
			laterExec(t, db, "the unrelated session route", `update issues set route = $2 where key = $1`, relayIssue, "session:"+laterHeld)
			thread := seedLaterCarriedRows(t, db, "a carried thread", laterCarried)
			var post string
			var event int64
			if path == "intent copy" {
				post, event = seedLaterRoleEdit(t, db, rig, thread, laterHeldRole)
			} else {
				post, event = seedLaterRolePair(t, db, rig, thread, laterHeldRole)
			}
			laterExec(t, db, "the still-pending release-1 attempt past the sweep window, with no claim", `
				update comment_deliveries set created_at = now() - interval '73 hours', claimed_at = null
				where comment_id = $1 and target = $2 and state = 'pending'
			`, post, "role:"+laterHeldRole)
			laterExec(t, db, "the message side's matching age and free claim", `
				update message_deliveries set created_at = now() - interval '73 hours', claimed_at = null
				where message_id = $1 and state = 'pending'
			`, post)
			destination := contracts.RoleTopicPrefix + "later-lookup-route"
			if path == "fallback role forward" {
				laterExec(t, db, "the published event's held role copy", `
					with published as (update events set published_at = now() where id = $3)
					insert into comment_fallback_copies (comment_id, destination, event_id, session_id)
					values ($1, $2, $3, 's-former-holder')
				`, post, destination, event)
			}
			reads := append(storetest.PostCommentSideReads[:len(storetest.PostCommentSideReads):len(storetest.PostCommentSideReads)], storetest.PostMessageSideReads...)
			before := storetest.LaterReleaseRows(t, db, []string{post}, reads...)
			deps := rig.deps(t)
			lookup := &laterRoleLookup{standInRoles: deps.RoleClaims.(standInRoles), failing: true}
			deps.RoleClaims = lookup
			publisher := &laterRolePublisher{lanePublisher: rig.published}
			deps.Publisher = publisher
			outbox := holding(t, deps)
			if path == "fallback role forward" {
				outbox.publishFallbackCopies(ctx, unfenced{})
				if held := readHeldCopy(t, db, post, destination); held.settled || held.published {
					t.Errorf("failed role lookup settled=%v published=%v, want the held copy retried", held.settled, held.published)
				}
			} else {
				outbox.scan(ctx, unfenced{})
				if publishedAt(t, db, event) != nil {
					t.Error("event published after a failed role lookup, want its session copy retried")
				}
			}
			if count := publisher.copies(contracts.LegacyAgentSubject(laterHeld), event); count != 0 {
				t.Errorf("failed role lookup sent %d event-key copies to %s, want none until its holder is known", count, laterHeld)
			}
			lookup.failing = false
			if path == "fallback role forward" {
				laterExec(t, db, "the held copy's next attempt", `update comment_fallback_copies set next_attempt_at = now() where comment_id = $1`, post)
				outbox.publishFallbackCopies(ctx, unfenced{})
				if held := readHeldCopy(t, db, post, destination); !held.settled || !held.published {
					t.Errorf("recovered role lookup settled=%v published=%v, want the unrelated holder's copy published", held.settled, held.published)
				}
			} else {
				dueNow(t, db, event)
				outbox.scan(ctx, unfenced{})
				if publishedAt(t, db, event) == nil {
					t.Error("event still unpublished after the role lookup recovered")
				}
			}
			if count := publisher.copies(contracts.LegacyAgentSubject(laterHeld), event); count != 1 {
				t.Errorf("recovered role lookup sent %d copies to unrelated recipient %s, want exactly one", count, laterHeld)
			}
			if count := publisher.copies(contracts.LegacyAgentSubject(laterPaired), event); count != 0 {
				t.Errorf("sent %d copies to the later release's holder, want none", count)
			}
			if sends := rig.listener.allSends(); len(sends) != 0 {
				t.Errorf("listener took relay sends %+v, want none", sends)
			}
			if after := storetest.LaterReleaseRows(t, db, []string{post}, reads...); !maps.Equal(before, after) {
				t.Errorf("the later release's rows changed:\n%s", storetest.LaterReleaseDiff(before, after))
			}
		})
	}
	laterBaseMessageIntentRow(t)
	laterSameGroupHistoricalKeyRow(t)
	laterHistoricalMentionKeys(t)
}

func laterBaseMessageIntentRow(t *testing.T) {
	for _, ownership := range []string{"only a base message intent", "an adoptable message attempt and no intent"} {
		t.Run("a carried mirror with "+ownership+" keeps its actual outcome", func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newRelayRig(t, newStandInListener(t, nil, nil))
			db := rig.database
			laterExec(t, db, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
			post := seedLaterCarriedMessageOwed(t, db)
			target := "session:" + laterMoved
			if ownership == "only a base message intent" {
				laterExec(t, db, "the base's sole message intent", `
					insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
					                              dedupe_id, claimed_at, created_at)
					select 'message', message_id, $2, attempt, 'issue:' || $3, session_id, 'direct', delivery,
					       $4, claimed_at, created_at
					from message_deliveries where message_id = $1
				`, post, target, relayIssue, model.MessageIdempotencyKey(post, "steer"))
			}
			var laterOnly bool
			if err := db.Pool.QueryRow(ctx, `select `+model.LaterReleaseSendsAloneSQL("d")+` from comment_deliveries d where comment_id = $1`, post).Scan(&laterOnly); err != nil {
				t.Fatal(err)
			}
			if laterOnly {
				t.Error("the carried mirror is marked later-release-only although this build owns its message attempt")
			}
			if skip, key, err := decidePostIntentCopy(ctx, rig.deps(t), post, laterMoved, []string{target}); skip || key != "" || !errors.Is(err, errIntentCopyWaits) {
				t.Errorf("pending base-owned mirror copy skip=%v key=%q err=%v, want a wait on its actual pending attempt", skip, key, err)
			}
			seedDelivery(t, db, post, target, laterMoved, "failed")
			deliveries, err := mentionDeliveriesOf(ctx, db.Pool, post)
			if err != nil {
				t.Fatal(err)
			}
			wantKey := contracts.AgentSendDedupeKey(laterMoved, model.CommentMentionIdempotencyKey(post, target, "steer"))
			if deliveries.sessions.state(laterMoved) != mentionResending || deliveries.settledKeys[laterMoved] != wantKey {
				t.Errorf("base-owned mirror state=%v keys=%v, want its resumed pending state and historical failed key %q", deliveries.sessions.state(laterMoved), deliveries.settledKeys, wantKey)
			}
			if len(deliveries.deliveredMentions) != 0 {
				t.Errorf("base-owned pending mirror counted as delivered: %v", deliveries.deliveredMentions)
			}
		})
	}
}

func laterSameGroupHistoricalKeyRow(t *testing.T) {
	t.Run("a failed attempt and later-only retry retain the same group's historical key", func(t *testing.T) {
		t.Parallel()
		rig := newRelayRig(t, newStandInListener(t, nil, nil))
		db := rig.database
		laterExec(t, db, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
		laterExec(t, db, "the addressee's session route", `update issues set route = $2 where key = $1`, relayIssue, "session:"+laterPaired)
		claimIssue(t, db, relayIssue, model.Actor{Kind: "session", ID: laterHeld})
		thread := seedLaterCarriedRows(t, db, "a carried thread", laterCarried)
		post, event := seedLaterMirroredPair(t, db, rig, thread, laterPaired)
		deliveries, err := mentionDeliveriesOf(context.Background(), db.Pool, post)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{laterPaired: contracts.AgentSendDedupeKey(laterPaired,
			model.CommentMentionIdempotencyKey(post, "session:"+laterPaired, "steer"))}
		if !maps.Equal(deliveries.settledKeys, want) || !maps.Equal(deliveries.fallbackKeys, want) {
			t.Errorf("same-group historical keys settled=%v failed=%v, want both %v", deliveries.settledKeys, deliveries.fallbackKeys, want)
		}
		if len(deliveries.deliveredMentions) != 0 {
			t.Errorf("later-only pending retry manufactured delivered sessions %v, want none", deliveries.deliveredMentions)
		}
		if state := deliveries.sessions.state(laterPaired); state != mentionLaterRelease {
			t.Errorf("retry's copy outcome=%v, want release-1-only without changing its failed predecessor's key", state)
		}
		reads := append(storetest.PostCommentSideReads[:len(storetest.PostCommentSideReads):len(storetest.PostCommentSideReads)], storetest.PostMessageSideReads...)
		before := storetest.LaterReleaseRows(t, db, []string{post}, reads...)
		publisher := &laterRolePublisher{lanePublisher: rig.published}
		deps := rig.deps(t)
		deps.Publisher = publisher
		outbox := holding(t, deps)
		outbox.scan(context.Background(), unfenced{})
		if publishedAt(t, db, event) == nil {
			t.Errorf("same-group later-release retry left event %d unpublished, want the event finished", event)
		}
		if count := publisher.copies(contracts.LegacyAgentSubject(laterPaired), event); count != 0 {
			t.Errorf("same-group later-release retry sent %d base copies to addressee %s, want none despite its historical failed key", count, laterPaired)
		}
		if count := publisher.copies(contracts.LegacyAgentSubject(laterHeld), event); count != 1 {
			t.Errorf("same-group later-release retry sent %d copies to unrelated claimant %s, want exactly one", count, laterHeld)
		}
		if sends := rig.listener.allSends(); len(sends) != 0 {
			t.Errorf("listener took relay sends %+v, want none", sends)
		}
		if after := storetest.LaterReleaseRows(t, db, []string{post}, reads...); !maps.Equal(before, after) {
			t.Errorf("the later release's rows changed:\n%s", storetest.LaterReleaseDiff(before, after))
		}
	})
}
