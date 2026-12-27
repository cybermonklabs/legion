package outbox

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	envoystore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type laterRolePublisher struct {
	*lanePublisher
	kept []keptPublish
}

func (p *laterRolePublisher) WindowUntil(deadline func() time.Time) bus.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

func (p *laterRolePublisher) Request(subject string, item contracts.Envelope, _ bus.RequestOptions) <-chan error {
	item.Topic = subject
	return p.PublishAsync(item)
}

func (p *laterRolePublisher) PublishStoredAsync(subject string, item contracts.Envelope, msgID string) <-chan error {
	p.mu.Lock()
	p.kept = append(p.kept, keptPublish{subject: subject, item: item, msgID: msgID})
	p.mu.Unlock()
	return answered(nil)
}

func (p *laterRolePublisher) keeps() []keptPublish {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]keptPublish(nil), p.kept...)
}

func (p *laterRolePublisher) copies(topic string, event int64) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	count := 0
	for _, item := range p.items {
		if item.Topic == topic && item.EventID == envelopeKey(event) {
			count++
		}
	}
	return count
}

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

func TestALaterReleasesAttemptDecidesNoRoleCopy(t *testing.T) {
	t.Parallel()
	const otherRole = "later-other"
	for _, row := range []struct {
		name          string
		edit          bool
		pinned        bool
		unclaimed     bool
		otherRoute    bool
		held          bool
		seenAgo       time.Duration
		lookupFailing bool
		forwards      int
		keeps         int
	}{
		{name: "a carried edit, its role held", edit: true, forwards: 1},
		{name: "a carried edit, its role unclaimed", edit: true, unclaimed: true, keeps: 1},
		{name: "a carried edit, another route role unclaimed", edit: true, unclaimed: true, otherRoute: true, keeps: 1},
		{name: "a mirror's session attempt, its session holding the route role", pinned: true, forwards: 1},
		{name: "a mirror's role attempt, its role held", forwards: 1},
		{name: "a mirror's role attempt, its role unclaimed", unclaimed: true, keeps: 1},
		{name: "a mirror's role attempt, its role's holder gone", unclaimed: true, seenAgo: 2 * session.GoneHorizon, keeps: 1},
		{name: "a mirror's role attempt whose role lookup fails, another route role unclaimed",
			unclaimed: true, otherRoute: true, lookupFailing: true, keeps: 1},
		{name: "a held copy of a mirror's session attempt, its session holding the route role", held: true, pinned: true, forwards: 1},
		{name: "a held copy of a mirror's role attempt, its role held", held: true, forwards: 1},
		{name: "a held copy of a mirror's role attempt, its role unclaimed", held: true, unclaimed: true, keeps: 1},
		{name: "a held copy of a mirror's role attempt whose role lookup fails, another route role unclaimed",
			held: true, unclaimed: true, otherRoute: true, lookupFailing: true, keeps: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			holders := map[string]string{}
			if !row.unclaimed {
				holders[laterHeldRole] = laterPaired
			}
			rig := newRelayRig(t, newStandInListener(t, map[string]string{laterPaired: answersStored}, holders))
			db := rig.database
			laterExec(t, db, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
			routeRole := laterHeldRole
			if row.otherRoute {
				routeRole = otherRole
			}
			laterExec(t, db, "the issue's role route", `update issues set route = $2 where key = $1`, relayIssue, "role:"+routeRole)
			claimIssue(t, db, relayIssue, model.Actor{Kind: "session", ID: laterHeld})
			thread := seedLaterCarriedRows(t, db, "a carried thread", laterCarried)
			var post string
			var event int64
			switch {
			case row.edit:
				post, event = seedLaterRoleEdit(t, db, rig, thread, laterHeldRole)
			case row.pinned:
				post, event = seedLaterMirroredPair(t, db, rig, thread, laterPaired)
			default:
				post, event = seedLaterRolePair(t, db, rig, thread, laterHeldRole)
			}
			claimant := contracts.LegacyAgentSubject(laterHeld)
			if row.held {
				laterExec(t, db, "the copies an earlier pass held back, and their event published", `
					with published as (update events set published_at = now() where id = $4)
					insert into comment_fallback_copies (comment_id, destination, event_id, session_id)
					values ($1, $2, $4, $5), ($1, $3, $4, $6)
				`, post, contracts.RoleTopicPrefix+routeRole, claimant, event, laterPaired, laterHeld)
			}
			reads := append(storetest.PostCommentSideReads[:len(storetest.PostCommentSideReads):len(storetest.PostCommentSideReads)], storetest.PostMessageSideReads...)
			before := storetest.LaterReleaseRows(t, db, []string{post}, reads...)

			publisher := &laterRolePublisher{lanePublisher: rig.published}
			deps := rig.deps(t)
			deps.Publisher = publisher
			if row.seenAgo != 0 {
				holder := roleClaimStub{holder: laterPaired, seenAgo: row.seenAgo, windows: roles.Windows{Now: roleRigNow}}
				deps.RoleClaims, deps.Sessions = holder, holder
			}
			if row.lookupFailing {
				deps.RoleClaims = &laterRoleLookup{standInRoles: deps.RoleClaims.(standInRoles), failing: true}
			}
			outbox := holding(t, deps)
			requireCopies := func(when string) {
				t.Helper()
				if count := publisher.copies(claimant, event); count != 1 {
					t.Errorf("%s, the claimant %s has %d copies of the event, want one", when, laterHeld, count)
				}
				if count := publisher.copies(contracts.LegacyAgentSubject(laterPaired), event); count != row.forwards {
					t.Errorf("%s, the route role's holder %s has %d copies of the event, want %d", when, laterPaired, count, row.forwards)
				}
				kept := publisher.keeps()
				if len(kept) != row.keeps {
					t.Errorf("%s, the route role's lane holds %d copies, want %d", when, len(kept), row.keeps)
				}
				for _, copy := range kept {
					if copy.subject != bus.KeptRoleSubject(routeRole) || copy.item.EventID != envelopeKey(event) {
						t.Errorf("%s, the outbox kept %+v, want event %d for %s", when, copy, event, routeRole)
					}
				}
			}
			outbox.scan(ctx, unfenced{})
			outbox.publishFallbackCopies(ctx, unfenced{})
			if publishedAt(t, db, event) == nil {
				t.Errorf("event %d is unpublished after one pass, want no wait on the later release's attempt", event)
			}
			requireCopies("while the later release owes the attempt")
			if after := storetest.LaterReleaseRows(t, db, []string{post}, reads...); !maps.Equal(before, after) {
				t.Errorf("the later release's rows changed:\n%s", storetest.LaterReleaseDiff(before, after))
			}
			laterExec(t, db, "the failure of the later release's attempts", `
				update comment_deliveries set state = 'failed', error = 'the later release could not send it'
				where comment_id = $1 and state = 'pending'
			`, post)
			outbox.scan(ctx, unfenced{})
			outbox.publishFallbackCopies(ctx, unfenced{})
			requireCopies("once the later release's attempt failed")
			if sends := rig.listener.allSends(); len(sends) != 0 {
				t.Errorf("listener took relay sends %+v, want none", sends)
			}
		})
	}
}

func TestTheOutboxSendsNoMentionOfALaterReleasesAnswer(t *testing.T) {
	t.Parallel()
	answerer := model.Actor{Kind: "session", ID: laterReplied}
	rig := newRelayRig(t, newStandInListener(t, map[string]string{laterHeld: answersStored}, map[string]string{laterHeldRole: laterHeld}))
	db := rig.database
	laterExec(t, db, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
	thread := seedLaterCarriedRows(t, db, "a carried thread", laterCarried)
	answer := seedComment(t, db, relayIssue, answerer, "An answer of the later release.", &thread)
	laterExec(t, db, "the answer's message", `
		insert into messages (id, issue_key, author, body, in_reply_to)
		select id, issue_key, author, body, $2 from comments where id = $1
	`, answer, thread)
	answered := appendEvent(t, db, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "comment.answered", Actor: answerer,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: answer, IssueKey: new(relayIssue), Author: answerer, Body: "An answer of the later release.", ReplyTo: &thread,
		}},
	})
	laterExec(t, db, "the answer's event, published", `update events set published_at = now() where id = $1`, answered.ID)
	_, edit := seedLaterRoleEditBy(t, db, rig, answer, laterHeldRole, answerer)
	reads := append(storetest.PostCommentSideReads[:len(storetest.PostCommentSideReads):len(storetest.PostCommentSideReads)], storetest.PostMessageSideReads...)
	before := storetest.LaterReleaseRows(t, db, []string{answer}, reads...)
	outbox := holding(t, rig.deps(t))
	outbox.scan(testwait.Context(t), unfenced{})
	if _, failed, fenced, _ := outbox.relayDueIntents(testwait.Context(t), unfenced{}, false); failed || fenced {
		t.Errorf("the intent pass failed=%v fenced=%v, want neither", failed, fenced)
	}
	if publishedAt(t, db, edit) == nil {
		t.Errorf("the edit %d is unpublished, want no wait on the later release's attempt", edit)
	}
	if sends := rig.listener.allSends(); len(sends) != 0 {
		t.Errorf("listener took relay sends %+v, want none", sends)
	}
	if after := storetest.LaterReleaseRows(t, db, []string{answer}, reads...); !maps.Equal(before, after) {
		t.Errorf("the later release's rows changed:\n%s", storetest.LaterReleaseDiff(before, after))
	}
}

func TestALaterReleasesAttemptLeavesTheMentionsThisBuildSettled(t *testing.T) {
	t.Parallel()
	laterBaseMessageIntentRow(t)
	laterSameGroupHistoricalKeyRow(t)
	laterHistoricalMentionKeys(t)
	laterAbandonedAttemptRow(t)
}

func laterAbandonedAttemptRow(t *testing.T) {
	t.Run("an abandoned attempt of this build beside a later-release attempt of the same session", func(t *testing.T) {
		t.Parallel()
		const abandonedTarget = "role:later-abandoned"
		rig := newRelayRig(t, newStandInListener(t, nil, nil))
		db := rig.database
		laterExec(t, db, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
		laterExec(t, db, "the addressee's session route", `update issues set route = $2 where key = $1`, relayIssue, "session:"+laterPaired)
		thread := seedLaterCarriedRows(t, db, "a carried thread", laterCarried)
		post, event := seedLaterMirroredPair(t, db, rig, thread, laterPaired)
		seedDelivery(t, db, post, abandonedTarget, laterPaired, "abandoned")
		publisher := &laterRolePublisher{lanePublisher: rig.published}
		deps := rig.deps(t)
		deps.Publisher = publisher
		holding(t, deps).scan(testwait.Context(t), unfenced{})
		if publishedAt(t, db, event) == nil {
			t.Errorf("event %d is unpublished, want no wait on the later release's attempt once the abandoned one is settled", event)
		}
		if count := publisher.copies(contracts.LegacyAgentSubject(laterPaired), event); count != 1 {
			t.Errorf("%s has %d copies of the event, want one", laterPaired, count)
		}
		states := laterString(t, db, "the two attempts' states", `
			select string_agg(target || ' ' || state, ', ' order by target, attempt) from comment_deliveries
			where comment_id = $1 and (target = $2 or state = 'pending')
		`, post, abandonedTarget)
		if want := abandonedTarget + " failed, session:" + laterPaired + " pending"; states != want {
			t.Errorf("the attempts read %q, want %q", states, want)
		}
	})
}

func laterBaseMessageIntentRow(t *testing.T) {
	for _, ownership := range []string{"only a base message intent", "an adoptable message attempt and no intent"} {
		t.Run("a carried mirror with "+ownership+" keeps its actual outcome", func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			rig := newRelayRig(t, newStandInListener(t, map[string]string{laterMoved: answersStored}, nil))
			db := rig.database
			laterExec(t, db, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
			post := seedLaterCarriedMessageOwed(t, db)
			target := "session:" + laterMoved
			event := seedLaterEdit(t, db, rig, post)
			laterExec(t, db, "the competing mention's session route", `update issues set route = $2 where key = $1`, relayIssue, "session:"+laterEdited)
			reads := []string{
				`select 'competing comment attempt', to_jsonb(d)::text from comment_deliveries d
				 where comment_id = any($1::uuid[]) and target = 'session:s-edited' and attempt = 1`,
				`select 'competing comment intent', to_jsonb(i)::text from delivery_intents i
				 where post_id = any($1::uuid[]) and post_kind = 'comment' and target = 'session:s-edited' and attempt = 1`,
			}
			before := storetest.LaterReleaseRows(t, db, []string{post}, reads...)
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
			if err := db.Pool.QueryRow(ctx, `select `+model.LaterReleaseSendsAloneSQL("d")+` from comment_deliveries d where comment_id = $1 and target = $2`, post, target).Scan(&laterOnly); err != nil {
				t.Fatal(err)
			}
			if laterOnly {
				t.Error("the carried mirror is marked later-release-only although this build owns its message attempt")
			}
			if skip, key, err := decidePostIntentCopy(ctx, rig.deps(t), post, laterMoved, []string{target}); skip || key != "" || !errors.Is(err, errIntentCopyWaits) {
				t.Errorf("pending base-owned mirror copy skip=%v key=%q err=%v, want a wait on its actual pending attempt", skip, key, err)
			}
			publisher := &laterRolePublisher{lanePublisher: rig.published}
			deps := rig.deps(t)
			deps.Publisher = publisher
			outbox := holding(t, deps)
			adoption, lost, err := outbox.adoptOldBuildAttempts(ctx, unfenced{})
			wantAdopted := 0
			if ownership == "an adoptable message attempt and no intent" {
				wantAdopted = 1
			}
			if err != nil || lost || adoption.took != wantAdopted {
				t.Errorf("base message adoption took=%d lost=%v err=%v, want took=%d despite the competing target's equal attempt", adoption.took, lost, err, wantAdopted)
			}
			for range 2 {
				if _, failed, fenced, _ := outbox.relayDueIntents(ctx, unfenced{}, false); failed || fenced {
					t.Errorf("base message relay failed=%v fenced=%v, want neither", failed, fenced)
				}
			}
			key := model.MessageIdempotencyKey(post, "steer")
			if sends := rig.listener.allSends(); len(sends) != 1 || sends[0].session != laterMoved || sends[0].attempt != 1 || sends[0].key != key {
				t.Errorf("listener took %+v, want A's latest owed attempt 1 sent once under original key %q and no send to B", sends, key)
			}
			if state := laterString(t, db, "the base-owned message attempt's outcome", `select state from message_deliveries where message_id = $1 and attempt = 1`, post); state != "sent" {
				t.Errorf("base-owned attempt state=%q, want sent", state)
			}
			outbox.scan(ctx, unfenced{})
			if publishedAt(t, db, event) == nil {
				t.Error("the competing mention's event remained unpublished")
			}
			if count := publisher.copies(contracts.LegacyAgentSubject(laterEdited), event); count != 1 {
				t.Errorf("the competing mention's session received %d copies of the event, want one", count)
			}
			if after := storetest.LaterReleaseRows(t, db, []string{post}, reads...); !maps.Equal(before, after) {
				t.Errorf("the competing target's release-1 attempt or intent changed:\n%s", storetest.LaterReleaseDiff(before, after))
			}
			post = seedLaterCarriedMessageOwed(t, db)
			if ownership == "only a base message intent" {
				laterExec(t, db, "the historical mirror's sole base message intent", `
					insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
					                              dedupe_id, claimed_at, created_at)
					select 'message', message_id, $2, attempt, 'issue:' || $3, session_id, 'direct', delivery,
					       $4, claimed_at, created_at
					from message_deliveries where message_id = $1
				`, post, target, relayIssue, model.MessageIdempotencyKey(post, "steer"))
			}
			seedDelivery(t, db, post, target, laterMoved, "failed")
			deliveries, err := mentionDeliveriesOf(ctx, db.Pool, post)
			if err != nil {
				t.Fatal(err)
			}
			wantKey := contracts.AgentSendDedupeKey(laterMoved, model.CommentMentionIdempotencyKey(post, target, "steer", 2))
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
	t.Run("a failed attempt beside a later-release attempt keys the copy", func(t *testing.T) {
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
			model.CommentMentionIdempotencyKey(post, "session:"+laterPaired, "steer", 1))}
		if !maps.Equal(deliveries.settledKeys, want) || !maps.Equal(deliveries.fallbackKeys, want) {
			t.Errorf("same-group historical keys settled=%v failed=%v, want both %v", deliveries.settledKeys, deliveries.fallbackKeys, want)
		}
		if len(deliveries.deliveredMentions) != 0 {
			t.Errorf("later-only pending retry manufactured delivered sessions %v, want none", deliveries.deliveredMentions)
		}
		if state := deliveries.sessions.state(laterPaired); state != mentionFailed {
			t.Errorf("the mention's outcome is %v, want its failed attempt's: the pending one is not this build's to send", state)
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
		if count := publisher.copies(contracts.LegacyAgentSubject(laterPaired), event); count != 1 {
			t.Errorf("the addressee %s has %d copies of the event, want one under its failed attempt's key", laterPaired, count)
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

func laterHistoricalMentionKeys(t *testing.T) {
	t.Run("later-release attempts preserve historical mention keys", func(t *testing.T) {
		t.Parallel()
		rig := newRelayRig(t, newStandInListener(t, nil, map[string]string{laterHeldRole: laterPaired}))
		db := rig.database
		laterExec(t, db, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
		post := seedLaterCarriedRows(t, db, "a carried post with genuine historical mention outcomes", laterCarried)
		for _, attempt := range []struct {
			target, session, state string
		}{
			{"role:a-later-only", "s-sent", "resumed"},
			{"role:b-later-only", "s-failed", "resumed"},
			{"role:c-later-only", "s-only-later", "resumed"},
			{"role:" + laterHeldRole, "", "resumed"},
			{"role:z-sent", "s-sent", "sent"},
			{"role:y-failed", "s-sent", "failed"},
			{"role:z-failed", "s-failed", "failed"},
		} {
			seedDelivery(t, db, post, attempt.target, attempt.session, attempt.state)
		}
		deliveries, err := mentionDeliveriesOf(context.Background(), db.Pool, post)
		if err != nil {
			t.Fatal(err)
		}
		resolveUnpinnedRoleMentions(context.Background(), rig.deps(t), deliveries)
		wantSettled := map[string]string{
			"s-sent":   contracts.AgentSendDedupeKey("s-sent", model.CommentMentionIdempotencyKey(post, "role:z-sent", "steer", 1)),
			"s-failed": contracts.AgentSendDedupeKey("s-failed", model.CommentMentionIdempotencyKey(post, "role:z-failed", "steer", 1)),
		}
		if !maps.Equal(deliveries.settledKeys, wantSettled) {
			t.Errorf("historical settled keys = %v, want %v", deliveries.settledKeys, wantSettled)
		}
		if !maps.Equal(deliveries.deliveredMentions, map[string]struct{}{"s-sent": {}}) {
			t.Errorf("historically delivered sessions = %v, want s-sent alone", deliveries.deliveredMentions)
		}
		wantFailed := map[string]string{
			"s-sent":   contracts.AgentSendDedupeKey("s-sent", model.CommentMentionIdempotencyKey(post, "role:y-failed", "steer", 1)),
			"s-failed": wantSettled["s-failed"],
		}
		if !maps.Equal(deliveries.fallbackKeys, wantFailed) {
			t.Errorf("failed mention keys = %v, want %v", deliveries.fallbackKeys, wantFailed)
		}
		if key := deliveries.unpinned.keyFor(laterPaired); key != "" {
			t.Errorf("unresolved later-release mention produced historical comment key %q, want none", key)
		}
		skip, keptKeys, err := decideKeptIntentCopy(context.Background(), rig.deps(t), post, "unrelated-route", []string{
			"role:a-later-only", "role:b-later-only", "role:c-later-only", "role:" + laterHeldRole,
			"role:z-sent", "role:y-failed", "role:z-failed",
		})
		if err != nil || skip || !maps.Equal(keptKeys, wantSettled) {
			t.Errorf("unrelated kept intent copy skip=%v keys=%v err=%v, want skip=false keys=%v", skip, keptKeys, err, wantSettled)
		}
	})
}
