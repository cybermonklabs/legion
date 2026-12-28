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
				claimant := []string{contracts.LegacyAgentSubject(laterHeld)}
				if !slices.Equal(owed, claimant) || next == nil || attempts != 1 {
					t.Errorf("unresolved mention owes %v, next=%v attempts=%d, want the claimant's copy owed, %v, and one retry despite its independent keep", owed, next, attempts, claimant)
				}
				laterExec(t, db, "the event's retry, held an hour out", `update events set next_attempt_at = now() + interval '1 hour' where id = $1`, event)
				_, next, _, _ = eventRecord(t, db, event)
				outbox.scan(context.Background(), unfenced{})
				owedAgain, nextAgain, attemptsAgain, _ := eventRecord(t, db, event)
				if !slices.Equal(owedAgain, claimant) || nextAgain == nil || next == nil || !nextAgain.Equal(*next) || attemptsAgain != attempts {
					t.Errorf("backed-off event owes %v, next=%v attempts=%d, want the claimant's copy still owed and its original retry schedule", owedAgain, nextAgain, attemptsAgain)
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
		wantSettled := map[string]string{
			"s-sent":   contracts.AgentSendDedupeKey("s-sent", model.CommentMentionIdempotencyKey(post, "role:z-sent", "steer")),
			"s-failed": contracts.AgentSendDedupeKey("s-failed", model.CommentMentionIdempotencyKey(post, "role:z-failed", "steer")),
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
