package outbox

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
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

func TestALaterReleasesRoleMentionDecidesOnlyItsAddresseesCopy(t *testing.T) {
	t.Parallel()
	const unrelatedRole = "later-unrelated"
	for _, row := range []struct {
		name      string
		edit      bool
		pinned    bool
		unclaimed bool
		unrelated bool
		seenAgo   time.Duration
	}{
		{name: "a legacy route role mentioned by a paired attempt whose holder is unresponsive", unclaimed: true, seenAgo: session.GoneHorizon / 2},
		{name: "an unclaimed route role mentioned by a carried edit", edit: true, unclaimed: true},
		{name: "an unrelated unclaimed route role beside a carried edit", edit: true, unclaimed: true, unrelated: true},
		{name: "a legacy session mention whose session holds the route role", pinned: true},
		{name: "a route role mentioned by a carried edit whose holder holds it", edit: true},
		{name: "a legacy unpinned role mention whose holder holds the route role"},
		{name: "a legacy unclaimed route role mentioned by a paired attempt", unclaimed: true},
		{name: "a legacy unrelated unclaimed route role beside a paired attempt", unclaimed: true, unrelated: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			holders := map[string]string{}
			if !row.unclaimed {
				holders[laterHeldRole] = laterPaired
			}
			rig := newRelayRig(t, newStandInListener(t, map[string]string{laterPaired: answersStored}, holders))
			db := rig.database
			laterExec(t, db, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
			routeRole := laterHeldRole
			if row.unrelated {
				routeRole = unrelatedRole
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
			reads := append(storetest.PostCommentSideReads[:len(storetest.PostCommentSideReads):len(storetest.PostCommentSideReads)], storetest.PostMessageSideReads...)
			before := storetest.LaterReleaseRows(t, db, []string{post}, reads...)
			if !row.edit && !row.unrelated {
				if claims := claimTuples(t, db, routeRole); len(claims) != 0 {
					t.Fatalf("the role already has holder observations %+v, want this legacy event to be its first observation", claims)
				}
				var earlier bool
				if err := db.Pool.QueryRow(context.Background(), `
					select exists (select 1 from events where issue_key = $1 and id < $2 and published_at is null)
				`, relayIssue, event).Scan(&earlier); err != nil {
					t.Fatal(err)
				}
				if earlier {
					t.Fatal("an earlier unpublished event could resolve the role first, want the suppressed legacy event first in its batch")
				}
			}
			publisher := &laterRolePublisher{lanePublisher: rig.published}
			deps := rig.deps(t)
			deps.Publisher = publisher
			if row.seenAgo != 0 {
				holder := roleClaimStub{holder: laterPaired, seenAgo: row.seenAgo, windows: roles.Windows{Now: roleRigNow}}
				deps.RoleClaims, deps.Sessions = holder, holder
			}
			var lookup *laterRoleLookup
			if row.unrelated && !row.edit {
				lookup = &laterRoleLookup{standInRoles: deps.RoleClaims.(standInRoles), failing: true}
				deps.RoleClaims = lookup
			}
			if lookup != nil {
				outbox := holding(t, deps)
				outbox.scan(context.Background(), unfenced{})
				if publishedAt(t, db, event) != nil {
					t.Error("event published while the later-release mention's role lookup failed, want its session copies retried")
				}
				if count := publisher.copies(contracts.LegacyAgentSubject(laterHeld), event); count != 0 {
					t.Errorf("unresolved mention sent %d claimant copies, want none until its holder is known", count)
				}
				if kept := publisher.keeps(); len(kept) != 1 || kept[0].subject != bus.KeptRoleSubject(routeRole) || kept[0].item.EventID != envelopeKey(event) {
					t.Errorf("unresolved unrelated mention kept %+v, want exactly one copy for the independently unclaimed route role", kept)
				}
				owed, next, attempts, _ := eventRecord(t, db, event)
				if !slices.Contains(owed, model.OwedAnySession) || next == nil || attempts != 1 {
					t.Errorf("unresolved mention owes %v, next=%v attempts=%d, want unknown-session obligations and one retry despite its independent keep", owed, next, attempts)
				}
				laterExec(t, db, "the event's retry, held an hour out", `update events set next_attempt_at = now() + interval '1 hour' where id = $1`, event)
				_, next, _, _ = eventRecord(t, db, event)
				outbox.scan(context.Background(), unfenced{})
				owedAgain, nextAgain, attemptsAgain, _ := eventRecord(t, db, event)
				if !slices.Contains(owedAgain, model.OwedAnySession) || nextAgain == nil || next == nil || !nextAgain.Equal(*next) || attemptsAgain != attempts {
					t.Errorf("backed-off event owes %v, next=%v attempts=%d, want its pending session obligations and original retry schedule", owedAgain, nextAgain, attemptsAgain)
				}
				if kept := publisher.keeps(); len(kept) != 1 {
					t.Errorf("continued lookup failure kept %d copies, want the independent keep exactly once", len(kept))
				}
				lookup.failing = false
				dueNow(t, db, event)
				outbox.scan(context.Background(), unfenced{})
				if count := publisher.copies(contracts.LegacyDispatchIssueSubject(relayIssue, "comment.created"), event); count != 1 {
					t.Errorf("lookup recovery published %d owner-topic copies, want exactly one across retries", count)
				}
			} else {
				stop, atRest := runResting(t, New(deps), clocktest.New(time.Time{}))
				t.Cleanup(stop)
				atRest("the role route's later-release-only mention")
			}
			if publishedAt(t, db, event) == nil {
				t.Errorf("event %d is unpublished, want no wait on the later release's attempt", event)
			}
			if rig.published.tookOn(contracts.LegacyAgentSubject(laterPaired), event) {
				t.Errorf("event %d was forwarded to the later release's recipient %s, want no forward", event, laterPaired)
			}
			if count := publisher.copies(contracts.LegacyAgentSubject(laterHeld), event); count != 1 {
				t.Errorf("event %d reached unrelated claimant %s %d times, want exactly one copy", event, laterHeld, count)
			}
			if !row.edit && !row.unrelated {
				recorded, _ := publishedDestinations(t, db, event)
				if slices.Contains(recorded, contracts.RoleTopicPrefix+routeRole) {
					t.Errorf("published destinations %v record the suppressed role route as delivered, want no role-topic destination", recorded)
				}
				if deliveries := roleDeliveries(t, db, routeRole); len(deliveries) != 0 {
					t.Errorf("suppressed role route has delivered_to facts %+v, want none", deliveries)
				}
				if !row.unclaimed {
					if holder := currentHolder(t, db, routeRole); holder != laterPaired {
						t.Errorf("role holder observation=%q, want resolved holder %q despite suppression", holder, laterPaired)
					}
					claims := claimTuplesUnder(t, db, routeRole, event)
					if len(claims) != 1 || !claims[0].Asserted || claims[0].ToID != laterPaired {
						t.Errorf("legacy event's holder observations %+v, want one assertion naming %s", claims, laterPaired)
					}
				}
				requireTuple(t, db, graphstore.KindComment, post, graphstore.TupleDeliveredTo, graphstore.KindSession, laterHeld, true)
			}
			kept := publisher.keeps()
			wantKeeps := 0
			if row.unrelated {
				wantKeeps = 1
			}
			if len(kept) != wantKeeps {
				t.Errorf("kept %d role copies, want %d: only the mentioned role's copy belongs to the later release", len(kept), wantKeeps)
			}
			for _, copy := range kept {
				if copy.subject != bus.KeptRoleSubject(routeRole) || copy.item.EventID != envelopeKey(event) {
					t.Errorf("kept %+v, want event %d for unrelated role %s", copy, event, routeRole)
				}
				if len(copy.item.MentionDedupeKeys) != 0 {
					t.Errorf("kept copy has historical mention keys %v, want none for later-release-only attempts", copy.item.MentionDedupeKeys)
				}
			}
			if sends := rig.listener.allSends(); len(sends) != 0 {
				t.Errorf("listener took relay sends %+v, want none", sends)
			}
			if count := storetest.LaterReleaseRows(t, db, []string{post}, storetest.PostFallbackCopiesRead)["fallback copies"]; count != "0" {
				t.Errorf("held %s fallback copies, want none", count)
			}
			if after := storetest.LaterReleaseRows(t, db, []string{post}, reads...); !maps.Equal(before, after) {
				t.Errorf("the later release's rows changed:\n%s", storetest.LaterReleaseDiff(before, after))
			}
		})
	}
	laterHeldRoleOutcomeRows(t)
}

func laterHeldRoleOutcomeRows(t *testing.T) {
	const routedRole = "later-fallback-route"
	for _, row := range []struct {
		name      string
		pinned    bool
		keep      bool
		unrelated bool
	}{
		{name: "a held role forward reconsidered for a later-release recipient/pinned", pinned: true},
		{name: "a held role forward reconsidered for a later-release recipient/unpinned"},
		{name: "a held role forward reconsidered for a later-release recipient/unrelated holder", unrelated: true},
		{name: "a held role keep reconsidered for a later-release role/same role", keep: true},
		{name: "a held role keep reconsidered for a later-release role/unrelated role", keep: true, unrelated: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := newStandInListener(t, map[string]string{laterPaired: answersStored}, nil)
			rig := newRelayRig(t, listener)
			db := rig.database
			laterExec(t, db, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
			thread := seedLaterCarriedRows(t, db, "a carried thread", laterCarried)
			var post string
			var event int64
			if row.pinned {
				post, event = seedLaterMirroredPair(t, db, rig, thread, laterPaired)
			} else {
				post, event = seedLaterRolePair(t, db, rig, thread, laterHeldRole)
			}
			routeRole := routedRole
			if row.keep && !row.unrelated {
				routeRole = laterHeldRole
			}
			destination := contracts.RoleTopicPrefix + routeRole
			laterExec(t, db, "the previously held role copy, keyed by a former holder", `
				insert into comment_fallback_copies (comment_id, destination, event_id, session_id)
				values ($1, $2, $3, $4)
			`, post, destination, event, laterPaired)
			if row.keep && row.unrelated {
				laterExec(t, db, "the held session copy beside the independent role keep", `
					insert into comment_fallback_copies (comment_id, destination, event_id, session_id)
					values ($1, $2, $3, $4)
				`, post, contracts.LegacyAgentSubject(laterHeld), event, laterHeld)
			}
			laterExec(t, db, "the held copy's event, already published", `update events set published_at = now() where id = $1`, event)
			if !row.keep {
				holder := laterPaired
				if row.unrelated {
					holder = laterHeld
				}
				listener.moveRole(routeRole, holder)
				listener.moveRole(laterHeldRole, laterPaired)
			}
			reads := append(storetest.PostCommentSideReads[:len(storetest.PostCommentSideReads):len(storetest.PostCommentSideReads)], storetest.PostMessageSideReads...)
			before := storetest.LaterReleaseRows(t, db, []string{post}, reads...)
			publisher := &laterRolePublisher{lanePublisher: rig.published}
			deps := rig.deps(t)
			deps.Publisher = publisher
			var lookup *laterRoleLookup
			if row.keep && row.unrelated {
				lookup = &laterRoleLookup{standInRoles: deps.RoleClaims.(standInRoles), failing: true}
				deps.RoleClaims = lookup
			}
			outbox := holding(t, deps)
			_, failed, lost := outbox.publishFallbackCopies(context.Background(), unfenced{})
			if failed || lost {
				t.Errorf("fallback pass failed=%v lost=%v, want neither", failed, lost)
			}
			held := readHeldCopy(t, db, post, destination)
			if !held.settled || held.published != row.unrelated || held.attempts != 0 {
				t.Errorf("held role copy settled=%v published=%v attempts=%d, want settled=true published=%v attempts=0", held.settled, held.published, held.attempts, row.unrelated)
			}
			if rig.published.tookOn(contracts.LegacyAgentSubject(laterPaired), event) {
				t.Errorf("held copy was forwarded to later-release recipient %s, want none", laterPaired)
			}
			wantForwards := 0
			if row.unrelated && !row.keep {
				wantForwards = 1
			}
			if count := publisher.copies(contracts.LegacyAgentSubject(laterHeld), event); count != wantForwards {
				t.Errorf("unrelated holder got %d copies, want %d", count, wantForwards)
			}
			wantKeeps := 0
			if row.keep && row.unrelated {
				wantKeeps = 1
			}
			if copies := publisher.keeps(); len(copies) != wantKeeps {
				t.Errorf("fallback kept %d copies, want %d", len(copies), wantKeeps)
			} else {
				for _, copy := range copies {
					if len(copy.item.MentionDedupeKeys) != 0 {
						t.Errorf("fallback keep has historical mention keys %v, want none", copy.item.MentionDedupeKeys)
					}
				}
			}
			if lookup != nil {
				sessionDestination := contracts.LegacyAgentSubject(laterHeld)
				if pending := readHeldCopy(t, db, post, sessionDestination); pending.settled || pending.published || pending.attempts != 1 || pending.due == nil {
					t.Errorf("unresolved mention left session copy %+v, want an unsettled copy with one failed read scheduled for retry", pending)
				}
				laterExec(t, db, "the held copies' retry, held an hour out", `
					update comment_fallback_copies set next_attempt_at = now() + interval '1 hour' where comment_id = $1 and settled_at is null
				`, post)
				outbox.publishFallbackCopies(context.Background(), unfenced{})
				if copies := publisher.keeps(); len(copies) != 1 {
					t.Errorf("continued mention lookup failure kept %d role copies, want the independent keep exactly once", len(copies))
				}
				lookup.failing = false
				laterExec(t, db, "the held copies' retry after mention lookup recovery", `
					update comment_fallback_copies set next_attempt_at = now() where comment_id = $1 and settled_at is null
				`, post)
				outbox.publishFallbackCopies(context.Background(), unfenced{})
				if kept := readHeldCopy(t, db, post, destination); !kept.settled || !kept.published || kept.attempts != 0 {
					t.Errorf("recovery left independent role copy %+v, want its original keep settled with no failed attempts", kept)
				}
				if copies := publisher.keeps(); len(copies) != 1 || copies[0].subject != bus.KeptRoleSubject(routeRole) || copies[0].item.EventID != envelopeKey(event) {
					t.Errorf("recovery kept %+v, want the independent role's event copy exactly once across retries", copies)
				}
				if pending := readHeldCopy(t, db, post, sessionDestination); !pending.settled || !pending.published || pending.attempts != 1 {
					t.Errorf("recovery left held session copy %+v, want its copy published after one failed read", pending)
				}
				if count := publisher.copies(sessionDestination, event); count != 1 {
					t.Errorf("recovered lookup sent %d held session copies, want exactly one", count)
				}
			}
			if sends := listener.allSends(); len(sends) != 0 {
				t.Errorf("listener took relay sends %+v, want none", sends)
			}
			if after := storetest.LaterReleaseRows(t, db, []string{post}, reads...); !maps.Equal(before, after) {
				t.Errorf("the later release's rows changed:\n%s", storetest.LaterReleaseDiff(before, after))
			}
		})
	}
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
			"s-sent":   contracts.AgentSendDedupeKey("s-sent", model.CommentMentionIdempotencyKey(post, "role:z-sent", "steer")),
			"s-failed": contracts.AgentSendDedupeKey("s-failed", model.CommentMentionIdempotencyKey(post, "role:z-failed", "steer")),
		}
		if !maps.Equal(deliveries.settledKeys, wantSettled) {
			t.Errorf("historical settled keys = %v, want %v", deliveries.settledKeys, wantSettled)
		}
		if !maps.Equal(deliveries.deliveredMentions, map[string]struct{}{"s-sent": {}}) {
			t.Errorf("historically delivered sessions = %v, want s-sent alone", deliveries.deliveredMentions)
		}
		wantFailed := map[string]string{
			"s-sent":   contracts.AgentSendDedupeKey("s-sent", model.CommentMentionIdempotencyKey(post, "role:y-failed", "steer")),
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
