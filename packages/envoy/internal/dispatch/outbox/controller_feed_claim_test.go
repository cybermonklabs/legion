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
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/sessiontiming"
)

func TestTheControllerWhoClaimsAVacantRoleReceivesItsPendingFeed(t *testing.T) {
	t.Parallel()
	const holder = "ses_kept_feed_controller"
	const text = "Created TT-1: Routed to a role nobody holds"
	rig := newRoleRig(t)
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
	rig.runOutboxOn(t, rig.deps())
	key := fmt.Sprintf("dispatch-%d", event.ID)
	testwait.Eventually(t, "Dispatch to schedule another try for the vacant role", func() bool {
		var pending bool
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select published_at is null and next_attempt_at is not null from event_delivery where id = $1
		`, event.ID).Scan(&pending); err != nil {
			t.Fatalf("read the pending controller feed: %v", err)
		}
		return pending
	})
	if kept := keptCopies(t, rig.client, feedRole); len(kept) != 0 {
		t.Fatalf("role %s's kept lane holds %+v, want nothing kept", feedRole, kept)
	}

	if err := rig.registerThenClaim(holder, feedRole); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "Dispatch's scheduled retry to reach the new holder without a role wake", func() bool {
		return publishedAt(t, rig.database, event.ID) != nil
	})
	received := rig.lastStored(t, contracts.LegacyAgentSubject(holder))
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

// At the role service no watch wakes the feed of a role that nobody held.
func TestAFeedAtTheRoleServiceGoesWithItsNextTimedTry(t *testing.T) {
	t.Parallel()
	const holder = "ses_timed_feed_controller"
	rig := newRoleRig(t)
	route := "role:" + feedRole
	seedIssue(t, rig.database, "TT-1", &route)
	event := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "alice"})
	asked := make(chan rolesend.Request, 8)
	deps := rig.deps()
	deps.RoleSender = sendsRoles(func(request rolesend.Request) rolesend.Answer {
		asked <- request
		return rolesend.Answer{Outcome: rolesend.Delivered, Holder: holder}
	})
	rig.runOutboxOn(t, deps)
	testwait.Until(t, "Dispatch to schedule another try for the vacant role", func() (string, bool) {
		var attempts int
		var wait *float64
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select attempt_count, extract(epoch from next_attempt_at - now())::float8 from event_delivery where id = $1 and published_at is null
		`, event.ID).Scan(&attempts, &wait); err != nil {
			t.Fatalf("read the pending controller feed: %v", err)
		}
		if wait == nil {
			return "no try scheduled", false
		}
		if *wait > retry.MaxDelay.Seconds() {
			t.Fatalf("after %d tries the next one is %.0f seconds away, want at most %s", attempts, *wait, retry.MaxDelay)
		}
		return fmt.Sprintf("%d tries, the next one in %.1f seconds", attempts, *wait), attempts > 0
	})
	if len(asked) != 0 {
		t.Fatalf("the role service was asked to send %+v to a role that nobody holds", <-asked)
	}

	if err := rig.registerThenClaim(holder, feedRole); err != nil {
		t.Fatal(err)
	}
	if sent := testwait.Receive(t, "the feed's timed try to reach the role service", asked); sent.Role != feedRole || !sent.ConnectedOnly {
		t.Errorf("the role service was asked to send to %q, to a running session alone: %t, want %q and true", sent.Role, sent.ConnectedOnly, feedRole)
	}
	testwait.Eventually(t, "Dispatch to record the feed as published", func() bool {
		return publishedAt(t, rig.database, event.ID) != nil
	})
}

func TestAControllerRoleClaimWakesItsPendingFeedBeforeRetry(t *testing.T) {
	t.Parallel()
	testControllerClaimWakesPendingFeed(t, false)
}

func TestAReplacementControllerClaimWakesAFeedWaitingOnAnUnresponsiveHolder(t *testing.T) {
	t.Parallel()
	testControllerClaimWakesPendingFeed(t, true)
}

func testControllerClaimWakesPendingFeed(t *testing.T, replacing bool) {
	t.Helper()
	const holder, previous = "ses_claim_wakes_feed", "ses_claim_wakes_previous"
	seed, public := testnats.User(t)
	grant := natsgrant.FamilyDeny(natsgrant.Dispatch("claim-wake-test", natslayout.StoreAccountWords()), natsgrant.FamilyGrantDispatch)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	rig := newRoleRigAs(t, server.AdminURL, server.URL(), seed)
	if replacing {
		rig.claimRegisteredAt(t, feedRole, previous, sessiontiming.LiveWindow+time.Minute)
		if resolution, err := resolveRole(t.Context(), rig.deps(), feedRole); err != nil || resolution.HolderState != "unresponsive" {
			t.Fatalf("before appending the feed: holder state %s, error %v; want unresponsive", resolution.HolderState, err)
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
	deps := rig.deps()
	deps.WatchControllerClaims = func(ctx context.Context, wake func(project string)) error {
		return roleresolution.WatchControllerClaims(ctx, rig.client, wake)
	}
	var releaseScan func()
	if replacing {
		initialConsumed := make(chan struct{})
		var watchers atomic.Int32
		watch := deps.WatchControllerClaims
		deps.WatchControllerClaims = func(ctx context.Context, wake func(project string)) error {
			watchers.Add(1)
			return watch(ctx, func(project string) {
				if project == "TT" {
					select {
					case <-initialConsumed:
					default:
						close(initialConsumed)
						return
					}
				}
				wake(project)
			})
		}
		deps.Listen = rig.database.Pool.Listener
		outbox := New(deps)
		scanDone, release := make(chan struct{}), make(chan struct{})
		releaseScan = sync.OnceFunc(func() { close(release) })
		var firstScan sync.Once
		setAfterRetryArmed(t, outbox, func(time.Duration) {
			firstScan.Do(func() {
				close(scanDone)
				<-release
			})
		})
		stop := runOn(t, outbox)
		t.Cleanup(func() {
			releaseScan()
			stop()
			if count := watchers.Load(); count != 1 {
				t.Fatalf("controller claim watcher restarted: got %d invocations, want 1", count)
			}
		})
		testwait.Receive(t, "the first completed scan to schedule the pending feeds' retries", scanDone)
		testwait.Receive(t, "the previous controller claim's initial replay to be consumed", initialConsumed)
	} else {
		rig.runOutboxOn(t, deps)
	}
	testwait.Eventually(t, "both feeds to wait for their project's controller", func() bool {
		var pending int
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select count(*) from event_delivery where id in ($1, $2) and published_at is null and next_attempt_at is not null
		`, event.ID, other.ID).Scan(&pending); err != nil {
			t.Fatalf("read pending feeds: %v", err)
		}
		return pending == 2
	})
	if _, err := rig.database.Pool.Exec(t.Context(), `update event_delivery_state set next_attempt_at = now() + interval '1 hour'
		where id in ($1, $2)`, event.ID, other.ID); err != nil {
		t.Fatalf("keep both retries outside the test's observation window: %v", err)
	}
	if replacing {
		rig.registeredAt(t, previous, sessiontiming.LiveWindow+time.Minute+roleresolution.GoneHorizon)
	}

	if err := rig.registerThenClaim(holder, feedRole); err != nil {
		t.Fatal(err)
	}
	if replacing {
		releaseScan()
	}
	testwait.Eventually(t, "the real role claim to deliver its feed without waiting for the retry", func() bool {
		return publishedAt(t, rig.database, event.ID) != nil
	})
	var unrelatedStillWaiting bool
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select published_at is null and next_attempt_at > now() + interval '30 minutes' from event_delivery where id = $1
	`, other.ID).Scan(&unrelatedStillWaiting); err != nil || !unrelatedStillWaiting {
		t.Fatalf("other project's retry moved on this claim: waiting=%v, error=%v", unrelatedStillWaiting, err)
	}
	if received := rig.lastStored(t, contracts.LegacyAgentSubject(holder)); received.SourceEventID != fmt.Sprint(event.ID) {
		t.Fatalf("controller received feed %q, want %d", received.SourceEventID, event.ID)
	}
}
