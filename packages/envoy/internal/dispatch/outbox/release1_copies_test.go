package outbox

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
)

type laterRolePublisher struct {
	*lanePublisher
	kept []keptPublish
}

func (p *laterRolePublisher) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

func (p *laterRolePublisher) Request(subject string, item contracts.Envelope, _ envoybustest.RequestOptions) <-chan error {
	item.Topic = subject
	return p.PublishAsync(item)
}

func (p *laterRolePublisher) PublishStoredAsync(subject string, item contracts.Envelope, msgID string, _ *envoybustest.KeptCopyIdentity) <-chan error {
	p.mu.Lock()
	p.kept = append(p.kept, keptPublish{subject: subject, item: item, msgID: msgID})
	p.mu.Unlock()
	return answered(nil)
}

func (p *laterRolePublisher) PublishAutomaticEnvelope(
	ctx context.Context, holder, subject string, item contracts.Envelope, msgID string, keep envoybustest.Keep,
) (envoybustest.StoredAck, error) {
	return admittedLanes{p.lanePublisher}.PublishAutomaticEnvelope(ctx, holder, subject, item, msgID, keep)
}

func (p *laterRolePublisher) PublishAutomaticEnvelopeUntil(
	ctx context.Context, holder, subject string, item contracts.Envelope, msgID string, keep envoybustest.Keep, deadline func() time.Time,
) (envoybustest.StoredAck, error) {
	return admittedLanes{p.lanePublisher}.PublishAutomaticEnvelopeUntil(ctx, holder, subject, item, msgID, keep, deadline)
}

func (p *laterRolePublisher) keeps() []keptPublish {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]keptPublish(nil), p.kept...)
}

func (p *laterRolePublisher) copies(topic string, event int64) int {
	return len(p.copyKeys(topic, event))
}

func (p *laterRolePublisher) copyKeys(topic string, event int64) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var keys []string
	for _, item := range p.items {
		if item.Topic == topic && item.EventID == envelopeKey(event) {
			keys = append(keys, item.DedupeKey)
		}
	}
	return keys
}

type laterRoleLookup struct{ standInRoles }

func (r laterRoleLookup) RoleClaim(ctx context.Context, role string) (roleresolution.RoleClaim, error) {
	if role == laterHeldRole {
		return roleresolution.RoleClaim{}, errors.New("the role claim store is unavailable")
	}
	return r.standInRoles.RoleClaim(ctx, role)
}

// The later release carried a message to s-carried into comments, and its edit mentions a role. The
// attempt for the role failed and named no session. That release keys it as the message, under which
// s-carried holds the text before the edit, so the edit's copy goes out under the key of the mention.
func TestAnEditOfACarriedMessageReachesTheMessagesSession(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t, newStandInListener(t, map[string]string{laterCarried: answersStored}, nil))
	db := rig.database
	laterExec(t, db, "the drop of comments_one_owner_or_session", `alter table comments drop constraint comments_one_owner_or_session`)
	laterExec(t, db, "T-1's route to s-carried", `update issues set route = $2 where key = $1`, relayIssue, "session:"+laterCarried)
	post := seedLaterCarriedRows(t, db, "s-carried, the text before the edit.", laterCarried)
	laterExec(t, db, "the message's delivery to s-carried", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state) values ($1, 'session:' || $2::text, 1, 'steer', $2, 'sent')
	`, post, laterCarried)
	_, edit := seedLaterRoleEdit(t, db, rig, post, laterHeldRole)
	laterExec(t, db, "the end of the attempt for the role", `
		with ended as (update delivery_intents set state = 'failed', settled_at = now() where event_id = $2)
		update comment_deliveries set state = 'failed', error = 'no session holds the role', claimed_at = null where comment_id = $1 and target like 'role:%'
	`, post, edit)

	publisher := &laterRolePublisher{lanePublisher: rig.published}
	deps := rig.deps(t)
	deps.Publisher = publisher
	holding(t, deps).scan(testwait.Context(t), unfenced{})
	subject := contracts.LegacyAgentSubject(laterCarried)
	if count := publisher.copies(subject, edit); count != 1 {
		t.Fatalf("s-carried has %d copies of the edit, want one", count)
	}
	want := contracts.AgentSendDedupeKey(laterCarried, model.CommentMentionIdempotencyKey(post, "role:"+laterHeldRole, "steer", 1))
	for _, item := range publisher.items {
		if item.Topic == subject && item.DedupeKey != want {
			t.Errorf("s-carried's copy of the edit goes under %q, want the mention's key %q", item.DedupeKey, want)
		}
	}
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
		seenAgo       time.Duration
		lookupFailing bool
		forwards      int
		keeps         int
	}{
		{name: "a carried edit, its role held", edit: true, forwards: 1},
		{name: "a carried edit, its role unclaimed", edit: true, unclaimed: true, keeps: 1},
		{name: "a carried edit, another route role unclaimed", edit: true, unclaimed: true, otherRoute: true, keeps: 1},
		{name: "a carried edit whose role lookup fails, another route role unclaimed",
			edit: true, unclaimed: true, otherRoute: true, lookupFailing: true, keeps: 1},
		{name: "a mirror's session attempt, its session holding the route role", pinned: true, forwards: 1},
		{name: "a mirror's role attempt, its role held", forwards: 1},
		{name: "a mirror's role attempt, its role unclaimed", unclaimed: true, keeps: 1},
		{name: "a mirror's role attempt, its role's holder gone", unclaimed: true, seenAgo: 2 * roleresolution.GoneHorizon, keeps: 1},
		{name: "a mirror's role attempt whose role lookup fails, another route role unclaimed",
			unclaimed: true, otherRoute: true, lookupFailing: true, keeps: 1},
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
			laterExec(t, db, "the drop of comments_one_owner_or_session", `alter table comments drop constraint comments_one_owner_or_session`)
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

			reads := append(storetest.PostCommentSideReads[:len(storetest.PostCommentSideReads):len(storetest.PostCommentSideReads)], storetest.PostMessageSideReads...)
			before := storetest.LaterReleaseRows(t, db, []string{post}, reads...)

			publisher := &laterRolePublisher{lanePublisher: rig.published}
			deps := rig.admittedDeps(t)
			deps.Publisher = publisher
			if row.seenAgo != 0 {
				holder := roleClaimStub{holder: laterPaired, seenAgo: row.seenAgo, windows: roleresolution.Windows{Now: roleRigNow}}
				deps.RoleClaims, deps.Sessions = holder, holder
			}
			if row.lookupFailing {
				deps.RoleClaims = laterRoleLookup{deps.RoleClaims.(standInRoles)}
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
					if copy.subject != envoybustest.KeptRoleSubject(routeRole) || copy.item.EventID != envelopeKey(event) {
						t.Errorf("%s, the outbox kept %+v, want event %d for %s", when, copy, event, routeRole)
					}
				}
			}
			outbox.scan(ctx, unfenced{})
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
	laterExec(t, db, "the drop of comments_one_owner_or_session", `alter table comments drop constraint comments_one_owner_or_session`)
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
	laterExec(t, db, "the answer's event, published", `update event_delivery_state set published_at = now() where id = $1`, answered.ID)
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
	laterFailedAttemptRow(t)
	laterHistoricalMentionKeys(t)
}

func laterBaseMessageIntentRow(t *testing.T) {
	for _, ownership := range []string{"only a base message intent", "an adoptable message attempt and no intent"} {
		t.Run("a carried mirror with "+ownership+" keeps its actual outcome", func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			rig := newRelayRig(t, newStandInListener(t, map[string]string{laterMoved: answersStored}, nil))
			db := rig.database
			laterExec(t, db, "the drop of comments_one_owner_or_session", `alter table comments drop constraint comments_one_owner_or_session`)
			post := seedLaterCarriedMessageOwed(t, db)
			target := "session:" + laterMoved
			laterExec(t, db, "the competing mention's session route", `update issues set route = $2 where key = $1`, relayIssue, "session:"+laterEdited)
			event := seedLaterEdit(t, db, rig, post)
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
			if err := db.Pool.QueryRow(ctx, `select `+model.MentionLeftToLaterReleaseSQL("d")+` from comment_deliveries d where comment_id = $1 and target = $2`, post, target).Scan(&laterOnly); err != nil {
				t.Fatal(err)
			}
			if laterOnly {
				t.Error("the carried mirror is marked later-release-only although this build owns its message attempt")
			}
			if skip, key, err := decidePostIntentCopy(ctx, rig.deps(t), post, event, laterMoved, []string{target}, nil); skip || key != "" || !errors.Is(err, errIntentCopyWaits) {
				t.Errorf("pending base-owned mirror copy skip=%v key=%q err=%v, want a wait on its actual pending attempt", skip, key, err)
			}
			publisher := &laterRolePublisher{lanePublisher: rig.published}
			deps := rig.admittedDeps(t)
			deps.Publisher = publisher
			outbox := holding(t, deps)
			took, lost, err := outbox.adoptOldBuildAttempts(ctx, unfenced{})
			wantAdopted := 0
			if ownership == "an adoptable message attempt and no intent" {
				wantAdopted = 1
			}
			if err != nil || lost || took != wantAdopted {
				t.Errorf("base message adoption took=%d lost=%v err=%v, want took=%d despite the competing target's equal attempt", took, lost, err, wantAdopted)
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
		})
	}
}

func laterFailedAttemptRow(t *testing.T) {
	t.Run("a failed attempt beside a later-release attempt holds back no copy", func(t *testing.T) {
		t.Parallel()
		rig := newRelayRig(t, newStandInListener(t, nil, nil))
		db := rig.database
		laterExec(t, db, "the drop of comments_one_owner_or_session", `alter table comments drop constraint comments_one_owner_or_session`)
		laterExec(t, db, "the addressee's session route", `update issues set route = $2 where key = $1`, relayIssue, "session:"+laterPaired)
		claimIssue(t, db, relayIssue, model.Actor{Kind: "session", ID: laterHeld})
		thread := seedLaterCarriedRows(t, db, "a carried thread", laterCarried)
		post, event := seedLaterMirroredPair(t, db, rig, thread, laterPaired)
		reads := append(storetest.PostCommentSideReads[:len(storetest.PostCommentSideReads):len(storetest.PostCommentSideReads)], storetest.PostMessageSideReads...)
		before := storetest.LaterReleaseRows(t, db, []string{post}, reads...)
		publisher := &laterRolePublisher{lanePublisher: rig.published}
		deps := rig.admittedDeps(t)
		deps.Publisher = publisher
		outbox := holding(t, deps)
		outbox.scan(context.Background(), unfenced{})
		if publishedAt(t, db, event) == nil {
			t.Errorf("same-group later-release retry left event %d unpublished, want the event finished", event)
		}
		if count := publisher.copies(contracts.LegacyAgentSubject(laterPaired), event); count != 1 {
			t.Errorf("the addressee %s has %d copies of the event, want one", laterPaired, count)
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
		laterExec(t, db, "the drop of comments_one_owner_or_session", `alter table comments drop constraint comments_one_owner_or_session`)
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
		wantSettled := map[string]string{
			"s-sent":   contracts.AgentSendDedupeKey("s-sent", model.CommentMentionIdempotencyKey(post, "role:z-sent", "steer", 1)),
			"s-failed": contracts.AgentSendDedupeKey("s-failed", model.CommentMentionIdempotencyKey(post, "role:z-failed", "steer", 1)),
		}
		skip, keptKeys, err := decideRoleIntentCopy(context.Background(), rig.deps(t), post, 0, "unrelated-route", "", []string{
			"role:a-later-only", "role:b-later-only", "role:c-later-only", "role:" + laterHeldRole,
			"role:z-sent", "role:y-failed", "role:z-failed",
		}, nil)
		if err != nil || skip || !maps.Equal(keptKeys, wantSettled) {
			t.Errorf("unrelated kept intent copy skip=%v keys=%v err=%v, want skip=false keys=%v", skip, keptKeys, err, wantSettled)
		}
	})
}
