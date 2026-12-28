package outbox

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/session"
	envoystore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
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

type laterHolderLookup struct {
	standInRoles
	failing bool
}

func (r *laterHolderLookup) Holder(ctx context.Context, id string) (session.SessionEntry, error) {
	if id != laterEdited {
		return r.standInRoles.Holder(ctx, id)
	}
	if r.failing {
		return session.SessionEntry{}, errors.New("the holder session store is unavailable")
	}
	return session.SessionEntry{UpdatedAt: r.Now().Add(-2 * session.GoneHorizon).UnixMilli()}, nil
}

func TestALaterReleasesRoleLookupAndOwnershipBoundaries(t *testing.T) {
	t.Parallel()
	for _, older := range []bool{false, true} {
		writer := "this build"
		if older {
			writer = "an older build"
		}
		for _, path := range []string{"intent copy", "legacy copy", "fallback role forward", "event role forward"} {
			t.Run("a later-release role lookup failure retries the "+path+" of an event of "+writer, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				rig := newRelayRig(t, newStandInListener(t, nil, map[string]string{
					laterHeldRole: laterPaired, "later-lookup-route": laterHeld,
				}))
				db := rig.database
				laterExec(t, db, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
				route := "session:" + laterHeld
				if path == "event role forward" {
					route = "role:later-lookup-route"
				}
				laterExec(t, db, "the unrelated session route", `update issues set route = $2 where key = $1`, relayIssue, route)
				claimIssue(t, db, relayIssue, model.Actor{Kind: "session", ID: laterPaired})
				thread := seedLaterCarriedRows(t, db, "a carried thread", laterCarried)
				var post string
				var event int64
				if path == "intent copy" {
					post, event = seedLaterRoleEdit(t, db, rig, thread, laterHeldRole)
				} else {
					post, event = seedLaterRolePair(t, db, rig, thread, laterHeldRole)
				}
				if older {
					unmark(t, db, event)
				}
				laterExec(t, db, "the still-pending release-1 attempt past the sweep window, with no claim", `
					update comment_deliveries set created_at = now() - interval '73 hours', claimed_at = null
					where comment_id = $1 and target = $2 and state = 'pending'
				`, post, "role:"+laterHeldRole)
				laterExec(t, db, "the message side's matching age and free claim", `
					update message_deliveries set created_at = now() - interval '73 hours', claimed_at = null
					where message_id = $1 and state = 'pending'
				`, post)
				var following model.Event
				if path == "legacy copy" {
					following = appendEvent(t, db, rig.broker, model.Event{
						IssueKey: new(relayIssue), Type: "issue.updated", Actor: laterAuthor,
						Payload: map[string]any{"title": "A later event on the same owner"},
					})
				}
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
				if path == "legacy copy" {
					topic := contracts.LegacyDispatchIssueSubject(relayIssue, "comment.created")
					if count := publisher.copies(topic, event); count != 1 {
						t.Errorf("unresolved mention published %d independent owner-topic copies, want exactly one", count)
					}
					owed, next, attempts, _ := eventRecord(t, db, event)
					if !slices.Contains(owed, model.OwedAnySession) || next == nil || attempts != 1 {
						t.Errorf("unresolved mention owes %v, next=%v attempts=%d, want unknown-session obligations and one retry", owed, next, attempts)
					}
					if count := publisher.copies(contracts.LegacyAgentSubject(laterHeld), following.ID); count != 0 {
						t.Errorf("later event overtook the unresolved mention with %d session copies, want none", count)
					}
					dueNow(t, db, following.ID)
					outbox.scan(ctx, unfenced{})
					if count := publisher.copies(contracts.LegacyAgentSubject(laterHeld), following.ID); count != 0 {
						t.Errorf("persisted incomplete-recipient obligations allowed %d later session copies during back-off, want none", count)
					}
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
					if following.ID != 0 {
						dueNow(t, db, following.ID)
					}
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
				if path == "legacy copy" {
					if publishedAt(t, db, following.ID) == nil {
						t.Errorf("later event %d remained unpublished after lookup recovery", following.ID)
					}
					if count := publisher.copies(contracts.LegacyAgentSubject(laterHeld), following.ID); count != 1 {
						t.Errorf("recovered ordering delivered %d later session copies, want exactly one", count)
					}
					topic := contracts.LegacyDispatchIssueSubject(relayIssue, "comment.created")
					if count := publisher.copies(topic, event); count != 1 {
						t.Errorf("recovery published %d earlier owner-topic copies, want no duplicate", count)
					}
					publisher.mu.Lock()
					earlierTopic, laterSession := -1, -1
					for index, item := range publisher.items {
						if item.Topic == topic && item.EventID == envelopeKey(event) && earlierTopic == -1 {
							earlierTopic = index
						}
						if item.Topic == contracts.LegacyAgentSubject(laterHeld) && item.EventID == envelopeKey(following.ID) {
							laterSession = index
						}
					}
					publisher.mu.Unlock()
					if earlierTopic < 0 || laterSession <= earlierTopic {
						t.Errorf("earlier owner topic was publish %d and later session copy %d, want the owner topic first", earlierTopic, laterSession)
					}
				}
				if sends := rig.listener.allSends(); len(sends) != 0 {
					t.Errorf("listener took relay sends %+v, want none", sends)
				}
				if after := storetest.LaterReleaseRows(t, db, []string{post}, reads...); !maps.Equal(before, after) {
					t.Errorf("the later release's rows changed:\n%s", storetest.LaterReleaseDiff(before, after))
				}
			})
		}
	}
	laterRecordedRoleRouteRow(t)
	laterSuppressedSessionRouteRow(t)
	laterAbandonedMentionRow(t)
	laterPartialHolderRows(t)
	laterBaseMessageIntentRow(t)
	laterSameGroupHistoricalKeyRow(t)
	laterHistoricalMentionKeys(t)
}

func laterRecordedRoleRouteRow(t *testing.T) {
	t.Run("a failed role lookup keeps the copy of the role route the write recorded", func(t *testing.T) {
		t.Parallel()
		const recorded, moved = "later-recorded-route", "later-moved-route"
		rig := newRelayRig(t, newStandInListener(t, nil, map[string]string{laterHeldRole: laterPaired}))
		db := rig.database
		laterExec(t, db, "the role route at the write", `update issues set route = $2 where key = $1`, relayIssue, "role:"+recorded)
		thread := seedLaterCarriedRows(t, db, "a carried thread", laterCarried)
		_, event := seedLaterRolePair(t, db, rig, thread, laterHeldRole)
		laterExec(t, db, "the role route at the publish", `update issues set route = $2 where key = $1`, relayIssue, "role:"+moved)
		deps := rig.deps(t)
		deps.RoleClaims = &laterRoleLookup{standInRoles: deps.RoleClaims.(standInRoles), failing: true}
		publisher := &laterRolePublisher{lanePublisher: rig.published}
		deps.Publisher = publisher
		holding(t, deps).scan(context.Background(), unfenced{})
		if kept := publisher.keeps(); len(kept) != 1 || kept[0].subject != bus.KeptRoleSubject(recorded) || kept[0].item.EventID != envelopeKey(event) {
			t.Errorf("the event's copies kept for a role are %+v, want one for %s", kept, recorded)
		}
		if count := publisher.copies(contracts.LegacyDispatchIssueSubject(relayIssue, "comment.created"), event); count != 1 {
			t.Errorf("the owner's topic took %d copies, want one", count)
		}
		if publishedAt(t, db, event) != nil {
			t.Error("the event is published although its mention's holder could not be read")
		}
	})
}

func laterSuppressedSessionRouteRow(t *testing.T) {
	t.Run("a failed role lookup leaves the lapsed mention of a suppressed session route as it was", func(t *testing.T) {
		t.Parallel()
		route := "session:" + laterHeld
		rig := newRelayRig(t, newStandInListener(t, nil, map[string]string{laterHeldRole: laterPaired}))
		db := rig.database
		laterExec(t, db, "the session route", `update issues set route = $2 where key = $1`, relayIssue, route)
		thread := seedLaterCarriedRows(t, db, "a carried thread", laterCarried)
		post, event := seedLaterRolePair(t, db, rig, thread, laterHeldRole)
		unmark(t, db, event)
		laterExec(t, db, "the route's suppression by the session's mention, in the event of an older build", `
			update events set payload = payload || jsonb_build_object('suppress_route', true, 'suppressed_route', $2::text,
			                                                          'suppressed_route_session_id', $3::text)
			where id = $1
		`, event, route, laterHeld)
		seedDelivery(t, db, post, route, laterHeld, "resumed")
		deps := rig.deps(t)
		deps.RoleClaims = &laterRoleLookup{standInRoles: deps.RoleClaims.(standInRoles), failing: true}
		holding(t, deps).scan(context.Background(), unfenced{})
		if held := laterString(t, db, "the copies held for the comment", `
			select count(*)::text from comment_fallback_copies where comment_id = $1
		`, post); held != "0" {
			t.Errorf("the batch held %s copies of the comment, want none: it cannot tell yet whom the role's mention reaches", held)
		}
		if attempt := commentAttempt(t, db, post, route, 1); attempt.state != model.DeliveryStatePending {
			t.Errorf("the session's attempt reads %+v, want it pending as it was", attempt)
		}
		if publishedAt(t, db, event) != nil {
			t.Error("the event is published although its mention's holder could not be read")
		}
	})
}

func laterAbandonedMentionRow(t *testing.T) {
	for _, row := range []struct {
		name, state string
		reached     bool
	}{
		{"does not reach a session that left the thread while only the later release sends its mention", "pending", false},
		{"reaches a session that left the thread once its mention failed", "failed", true},
	} {
		t.Run("an edit "+row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayRig(t, newStandInListener(t, nil, nil))
			db := rig.database
			thread := seedComment(t, db, relayIssue, laterAuthor, "a thread", nil)
			seedComment(t, db, relayIssue, model.Actor{Kind: "session", ID: laterCarried}, "a reply of the session", &thread)
			laterExec(t, db, "the session's leave of the thread", `
				insert into comment_thread_follows (comment_id, session_id, follows) values ($1, $2, false)
			`, thread, laterCarried)
			post := seedLaterCarriedPostClaimFree(t, db)
			laterExec(t, db, "the carried post's place in the thread", `update comments set reply_to = $2 where id = $1`, post, thread)
			laterExec(t, db, "its attempt past the sweep window", `
				update comment_deliveries set state = $2, created_at = now() - interval '73 hours' where comment_id = $1
			`, post, row.state)
			edit := appendEvent(t, db, rig.broker, model.Event{
				IssueKey: new(relayIssue), Type: "comment.edited", Actor: laterAuthor, Notify: true,
				Payload: model.CommentEventPayload{Comment: model.Comment{
					ID: post, IssueKey: new(relayIssue), Author: laterAuthor, Body: "s-carried, an edited message.", ReplyTo: &thread,
					Mentions: []model.Mention{{Target: "session:" + laterCarried, Delivery: "steer", SessionID: new(laterCarried)}},
				}},
			})
			recorded := storetest.ReadRecipientRows(t, db, []int64{edit.ID})[edit.ID]
			if reached := slices.ContainsFunc(recorded, func(recipient storetest.RecipientRow) bool {
				return recipient.Addressee == laterCarried
			}); reached != row.reached {
				t.Errorf("the edit's recorded recipients are %+v, naming the session: %t, want %t", recorded, reached, row.reached)
			}
		})
	}
}

func laterPartialHolderRows(t *testing.T) {
	const routeRole = "later-partial-holder-route"
	for _, path := range []string{"intent copy", "legacy copy", "fallback role forward"} {
		t.Run("a partial holder session lookup retries the "+path, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			rig := newRelayRig(t, newStandInListener(t, nil, map[string]string{routeRole: laterEdited}))
			db := rig.database
			laterExec(t, db, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
			laterExec(t, db, "the independent role route", `update issues set route = $2 where key = $1`, relayIssue, "role:"+routeRole)
			claimIssue(t, db, relayIssue, model.Actor{Kind: "session", ID: laterHeld})
			thread := seedLaterCarriedRows(t, db, "a carried thread", laterCarried)
			var post string
			var event int64
			if path == "intent copy" {
				post, event = thread, seedLaterEdit(t, db, rig, thread)
			} else {
				post, event = seedLaterMirroredPair(t, db, rig, thread, laterEdited)
			}
			destination := contracts.RoleTopicPrefix + routeRole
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
			lookup := &laterHolderLookup{standInRoles: deps.RoleClaims.(standInRoles), failing: true}
			deps.Sessions = lookup
			publisher := &laterRolePublisher{lanePublisher: rig.published}
			deps.Publisher = publisher
			outbox := holding(t, deps)
			if path == "fallback role forward" {
				outbox.publishFallbackCopies(ctx, unfenced{})
				held := readHeldCopy(t, db, post, destination)
				if held.settled || held.published || held.attempts != 1 || held.due == nil {
					t.Errorf("partial holder lookup left held copy %+v, want an unsettled failed read scheduled for retry", held)
				}
			} else {
				outbox.scan(ctx, unfenced{})
				_, next, attempts, _ := eventRecord(t, db, event)
				if publishedAt(t, db, event) != nil || attempts != 1 || next == nil {
					t.Errorf("partial holder lookup published=%v attempts=%d next=%v, want the role copy retried", publishedAt(t, db, event), attempts, next)
				}
			}
			if count := publisher.copies(contracts.LegacyAgentSubject(laterEdited), event); count != 0 {
				t.Errorf("partial holder lookup sent %d copies to the release-1 addressee, want none", count)
			}
			if kept := publisher.keeps(); len(kept) != 0 {
				t.Errorf("partial holder lookup kept %d copies before its session was known, want none", len(kept))
			}
			lookup.failing = false
			if path == "fallback role forward" {
				laterExec(t, db, "the held copy's retry", `update comment_fallback_copies set next_attempt_at = now() where comment_id = $1`, post)
				outbox.publishFallbackCopies(ctx, unfenced{})
				held := readHeldCopy(t, db, post, destination)
				if !held.settled || !held.published || held.attempts != 1 {
					t.Errorf("gone holder recovery left held copy %+v, want a published keep after its one failed read", held)
				}
			} else {
				dueNow(t, db, event)
				outbox.scan(ctx, unfenced{})
				if publishedAt(t, db, event) == nil {
					t.Error("the event stayed unpublished after its route holder resolved gone")
				}
				if count := publisher.copies(contracts.LegacyAgentSubject(laterHeld), event); count != 1 {
					t.Errorf("unrelated claimant received %d copies across retry, want exactly one", count)
				}
			}
			if kept := publisher.keeps(); len(kept) != 1 || kept[0].subject != bus.KeptRoleSubject(routeRole) || kept[0].item.EventID != envelopeKey(event) {
				t.Errorf("gone holder recovery kept %+v, want one event copy for the independent route role's next holder", kept)
			}
			if count := publisher.copies(contracts.LegacyAgentSubject(laterEdited), event); count != 0 {
				t.Errorf("gone holder recovery sent %d copies to the release-1 addressee, want none", count)
			}
			if sends := rig.listener.allSends(); len(sends) != 0 {
				t.Errorf("listener took relay sends %+v, want none", sends)
			}
			if after := storetest.LaterReleaseRows(t, db, []string{post}, reads...); !maps.Equal(before, after) {
				t.Errorf("the later release's rows changed:\n%s", storetest.LaterReleaseDiff(before, after))
			}
		})
	}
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
			if skip, key, err := decidePostIntentCopy(ctx, rig.deps(t), post, laterMoved, []string{target}, true); skip || key != "" || !errors.Is(err, errIntentCopyWaits) {
				t.Errorf("pending base-owned mirror copy skip=%v key=%q err=%v, want a wait on its actual pending attempt", skip, key, err)
			}
			publisher := &laterRolePublisher{lanePublisher: rig.published}
			deps := rig.deps(t)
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
			if count := publisher.copies(contracts.LegacyAgentSubject(laterEdited), event); count != 0 {
				t.Errorf("the competing mention received %d base copies, want none", count)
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
