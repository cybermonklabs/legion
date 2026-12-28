package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/natsgrant"
)

func registerThenClaim(t *testing.T, buckets *listenerservertest.Buckets, holder string) {
	t.Helper()
	if err := buckets.Register(holder); err != nil {
		t.Fatalf("register %s: %v", holder, err)
	}
	if err := buckets.Claim(holder, feedRole); err != nil {
		t.Fatalf("claim %s for %s: %v", feedRole, holder, err)
	}
}

// claimsOnly reads role claims from the claims the outbox was given and watches no controller
// claim, so the outbox finds no watch to wake a pending feed on. C is the claim type those claims
// read.
type claimsOnly[C any] struct {
	read interface {
		RoleClaim(ctx context.Context, role string) (C, error)
	}
}

func (claims claimsOnly[C]) RoleClaim(ctx context.Context, role string) (C, error) {
	return claims.read.RoleClaim(ctx, role)
}

func withoutControllerWatch[C any](read interface {
	RoleClaim(ctx context.Context, role string) (C, error)
}) claimsOnly[C] {
	return claimsOnly[C]{read: read}
}

func TestTheControllerWhoClaimsAVacantRoleReceivesItsPendingFeed(t *testing.T) {
	t.Parallel()
	const holder = "ses_kept_feed_controller"
	const text = "Created TT-1: Routed to a role nobody holds"
	rig := newRoleRig(t)
	buckets := listenerservertest.OpenBuckets(t, rig.url, roleRigNow)
	route := "role:" + feedRole
	seedIssue(t, rig.database, "TT-1", &route)
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		ProjectKey: new("TT"), Project: "TT", Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor,
		Payload: model.ControllerFeedEventPayload{
			Project: "TT",
			Write:   model.ControllerFeedWrite{EventType: "issue.created", EventID: 42, Actor: model.Actor{Kind: "user", ID: "alice"}},
			Changes: []model.ControllerFeedChange{{Kind: "created", Issue: "TT-1", Title: "Routed to a role nobody holds"}},
			Text:    text,
		},
	})
	deps := rig.deps()
	deps.RoleClaims = withoutControllerWatch(deps.RoleClaims)
	rig.runOutboxOn(t, deps)
	key := fmt.Sprintf("dispatch-%d", event.ID)
	testwait.Eventually(t, "Dispatch to schedule another try for the vacant role", func() bool {
		var pending bool
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select published_at is null and next_attempt_at is not null from events where id = $1
		`, event.ID).Scan(&pending); err != nil {
			t.Fatalf("read the pending controller feed: %v", err)
		}
		return pending
	})
	if kept := keptCopies(t, rig.client, feedRole); len(kept) != 0 {
		t.Fatalf("role %s's kept lane holds %+v, want nothing kept", feedRole, kept)
	}

	registerThenClaim(t, buckets, holder)
	testwait.Eventually(t, "Dispatch's scheduled retry to reach the new holder without a role wake", func() bool {
		return publishedAt(t, rig.database, event.ID) != nil
	})
	received := buckets.LastStored(t, contracts.LegacyAgentSubject(holder))
	var body struct {
		Type    string                           `json:"type"`
		Payload model.ControllerFeedEventPayload `json:"payload"`
	}
	if err := json.Unmarshal([]byte(received.Payload), &body); err != nil {
		t.Fatalf("decode the controller's feed event: %v", err)
	}
	if received.Topic != feedTopic || received.DedupeKey != contracts.RoleForwardDedupePrefix+key ||
		received.KeptAt != nil || body.Type != "controller.feed" || body.Payload.Project != "TT" || body.Payload.Text != text {
		t.Fatalf("received %+v with payload %+v, want the pending feed %s and its text", received, body, key)
	}
}

func TestAControllerRoleClaimWakesItsPendingFeedBeforeRetry(t *testing.T) {
	t.Parallel()
	testControllerClaimWakesPendingFeed(t, false)
}

func TestAReplacementControllerClaimWakesAFeedWaitingOnAnUnresponsiveHolder(t *testing.T) {
	t.Parallel()
	testControllerClaimWakesPendingFeed(t, true)
}

type replacementControllerClaims[C any] struct {
	claimsOnly[C]
	watch           controllerClaimsWatcher
	initialConsumed chan struct{}
	watchers        atomic.Int32
}

// replacementClaimsOf watches controller claims through read's own watch.
func replacementClaimsOf[C any](read interface {
	RoleClaim(ctx context.Context, role string) (C, error)
}) *replacementControllerClaims[C] {
	return &replacementControllerClaims[C]{
		claimsOnly:      claimsOnly[C]{read: read},
		watch:           read.(controllerClaimsWatcher),
		initialConsumed: make(chan struct{}),
	}
}

func (claims *replacementControllerClaims[C]) WatchControllerClaims(ctx context.Context, wake func(project string)) error {
	claims.watchers.Add(1)
	return claims.watch.WatchControllerClaims(ctx, func(project string) {
		if project == "TT" {
			select {
			case <-claims.initialConsumed:
			default:
				close(claims.initialConsumed)
				return
			}
		}
		wake(project)
	})
}

func testControllerClaimWakesPendingFeed(t *testing.T, replacing bool) {
	t.Helper()
	const holder, previous = "ses_claim_wakes_feed", "ses_claim_wakes_previous"
	seed, public := testnats.User(t)
	grant := natsgrant.Dispatch("claim-wake-test")
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	rig := newRoleRigAs(t, server.AdminURL, server.URL(), seed)
	buckets := listenerservertest.OpenBuckets(t, rig.url, roleRigNow)
	if replacing {
		rig.claimRegisteredAt(t, feedRole, previous, listenerservertest.LiveWindow+time.Minute)
		if state := buckets.HolderState(t, feedRole); state != "unresponsive" {
			t.Fatalf("before appending the feed: holder state %s; want unresponsive", state)
		}
	}
	route := "role:" + feedRole
	seedIssue(t, rig.database, "TT-1", &route)
	if _, err := rig.database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee)
		values ('OTHER', 'Other', 'alice')`); err != nil {
		t.Fatalf("create the other project: %v", err)
	}
	addFeed := func(project string) model.Event {
		t.Helper()
		return appendEvent(t, rig.database, rig.broker, model.Event{
			ProjectKey: &project, Project: project, Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor,
			Payload: model.ControllerFeedEventPayload{Project: project, Text: "A feed waiting for a holder"},
		})
	}
	event, other := addFeed("TT"), addFeed("OTHER")
	var releaseScan func()
	if replacing {
		deps := rig.deps()
		claims := replacementClaimsOf(deps.RoleClaims)
		deps.RoleClaims = claims
		deps.Listen = rig.database.Pool.Listener
		outbox := New(deps)
		scanDone, release := make(chan struct{}), make(chan struct{})
		releaseScan = sync.OnceFunc(func() { close(release) })
		var firstScan sync.Once
		outbox.afterRetryArmed = func(time.Duration) {
			firstScan.Do(func() {
				close(scanDone)
				<-release
			})
		}
		stop := runOn(t, outbox)
		t.Cleanup(func() {
			releaseScan()
			stop()
			if count := claims.watchers.Load(); count != 1 {
				t.Fatalf("controller claim watcher restarted: got %d invocations, want 1", count)
			}
		})
		testwait.Receive(t, "the first completed scan to schedule the pending feeds' retries", scanDone)
		testwait.Receive(t, "the previous controller claim's initial replay to be consumed", claims.initialConsumed)
	} else {
		rig.runOutboxOn(t, rig.deps())
	}
	testwait.Eventually(t, "both feeds to wait for their project's controller", func() bool {
		var pending int
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select count(*) from events where id in ($1, $2) and published_at is null and next_attempt_at is not null
		`, event.ID, other.ID).Scan(&pending); err != nil {
			t.Fatalf("read pending feeds: %v", err)
		}
		return pending == 2
	})
	if _, err := rig.database.Pool.Exec(t.Context(), `update events set next_attempt_at = now() + interval '1 hour'
		where id in ($1, $2)`, event.ID, other.ID); err != nil {
		t.Fatalf("keep both retries outside the test's observation window: %v", err)
	}
	if replacing {
		buckets.RegisteredAt(t, previous, roleRigNow().Add(-(listenerservertest.LiveWindow + time.Minute + listenerservertest.GoneHorizon)))
	}

	registerThenClaim(t, buckets, holder)
	if replacing {
		releaseScan()
	}
	testwait.Eventually(t, "the real role claim to deliver its feed without waiting for the retry", func() bool {
		return publishedAt(t, rig.database, event.ID) != nil
	})
	var unrelatedStillWaiting bool
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select published_at is null and next_attempt_at > now() + interval '30 minutes' from events where id = $1
	`, other.ID).Scan(&unrelatedStillWaiting); err != nil || !unrelatedStillWaiting {
		t.Fatalf("other project's retry moved on this claim: waiting=%v, error=%v", unrelatedStillWaiting, err)
	}
	if received := buckets.LastStored(t, contracts.LegacyAgentSubject(holder)); received.SourceEventID != fmt.Sprint(event.ID) {
		t.Fatalf("controller received feed %q, want %d", received.SourceEventID, event.ID)
	}
}
