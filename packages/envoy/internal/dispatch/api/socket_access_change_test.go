package api

import (
	"context"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnAccessChangeAppliesFromTheNextRelayedBatch(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	notices := newNoticeHub(database)
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	public := createPlainIssue(t, rig.handler, "OPEN")
	hidden := createPlainIssue(t, rig.handler, "VAULT")
	client := rig.dialBuild(t, "dev", asUser("bob"))
	subscribeEvents(t, client, "events", nil)
	notices.run(t)
	first := seedEvents(t, database, hidden, 1, 0)
	if got := nextEventID(t, client, "events"); got != first {
		t.Fatalf("event while VAULT is public = %d, want %d", got, first)
	}
	epoch := rig.served.socketAccess.Epoch()
	hideSocketProject(t, rig)
	testwait.Receive(t, "the access notice", epoch)
	revokedID := seedEvents(t, database, hidden, 1, 0)
	publicID := seedEvents(t, database, public, 1, 0)
	for {
		_, event := nextEvent(t, client, "events")
		if event.ID == revokedID || event.IssueKey != nil && *event.IssueKey == hidden {
			t.Fatalf("next relayed batch leaked hidden event %d of %s", event.ID, hidden)
		}
		if event.ID == publicID {
			break
		}
	}
}

func TestAnAccessChangeRecomputesAViewerSpecificView(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	notices := newNoticeHub(database)
	now := time.Now().UTC()
	fake := clocktest.New(now)
	rig := newLiveSocketRig(t, testServerOptions{store: database, notices: notices.hub, clock: fake}, nil)
	hub := rig.hubOnClock(fake)
	public := createPlainIssue(t, rig.handler, "OPEN")
	hidden := createPlainIssue(t, rig.handler, "VAULT")
	seedHubSettings(t, database)
	publicPR := hubPR(1, now.Add(-3*time.Hour))
	publicPR.IssueKey = &public
	upsertPR(t, database, publicPR)
	hiddenPR := hubPR(2, now.Add(-2*time.Hour))
	hiddenPR.IssueKey = &hidden
	upsertPR(t, database, hiddenPR)
	notices.run(t)
	alice := rig.dialBuild(t, "dev", asUser("alice"))
	bob := rig.dialBuild(t, "dev", asUser("bob"))
	view := timelineRange(now.Add(-48*time.Hour), now, "")
	alice.send(t, deliverySubscribe("timeline", view))
	bob.send(t, deliverySubscribe("timeline", view))
	aliceSnap := alice.snapshot(t, "timeline")
	bobSnap := bob.snapshot(t, "timeline")
	for _, snapshot := range []DeliveryLiveSnapshot{aliceSnap, bobSnap} {
		if _, ok := snapshot.Revs.Items["prs"]["acme/widgets#2"]; !ok {
			t.Fatalf("initial all-public timeline omitted acme/widgets#2: %v", snapshot.Revs.Items["prs"])
		}
	}
	hub.settle(t)
	epoch := rig.served.socketAccess.Epoch()
	hideSocketProject(t, rig)
	testwait.Receive(t, "the privacy change to invalidate delivery views", epoch)
	hub.passQuiet(t)
	for {
		frame := bob.next(t, "bob's recomputed timeline after VAULT became private")
		if _, ok := frame.(DeliveryLiveFreshness); ok {
			continue
		}
		switch update := frame.(type) {
		case DeliveryLiveSnapshot:
			if _, leaked := update.Revs.Items["prs"]["acme/widgets#2"]; leaked {
				t.Fatalf("bob's recomputed snapshot still holds hidden acme/widgets#2: %v", update.Revs.Items["prs"])
			}
			if _, ok := update.Revs.Items["prs"]["acme/widgets#1"]; !ok {
				t.Fatalf("bob's recomputed snapshot lost public acme/widgets#1: %v", update.Revs.Items["prs"])
			}
		case DeliveryLiveDelta:
			if !slices.Contains(update.Items["prs"].Remove, "acme/widgets#2") {
				t.Fatalf("bob's recomputed delta did not remove hidden acme/widgets#2: %+v", update)
			}
		default:
			t.Fatalf("unexpected delivery frame %+v", frame)
		}
		break
	}
	third := hubPR(3, now.Add(-time.Hour))
	third.IssueKey = &hidden
	upsertPR(t, database, third)
	hub.passQuiet(t)
	for {
		frame := alice.next(t, "alice's timeline after VAULT became private")
		if _, ok := frame.(DeliveryLiveFreshness); ok {
			continue
		}
		switch update := frame.(type) {
		case DeliveryLiveSnapshot:
			if _, ok := update.Revs.Items["prs"]["acme/widgets#3"]; ok {
				return
			}
		case DeliveryLiveDelta:
			if slices.Contains(liveUpsertIDs(t, update, "prs"), "acme/widgets#3") {
				return
			}
		default:
			t.Fatalf("unexpected owner delivery frame %+v", frame)
		}
	}
}

func TestASocketFollowsAnAccessChangeWhenTheNoticeIsLost(t *testing.T) {
	t.Parallel()
	t.Run("events_opened_all_public_then_private_without_notice", func(t *testing.T) {
		database := storetest.Open(t)
		seedPeople(t, database, "alice", "bob")
		fake := clocktest.New(time.Now())
		rig := newLiveSocketRig(t, testServerOptions{
			store: database, clock: fake, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
		}, nil)
		public := createPlainIssue(t, rig.handler, "OPEN")
		hidden := createPlainIssue(t, rig.handler, "VAULT")
		client := rig.dialBuild(t, "dev", asUser("bob"))
		subscribeEvents(t, client, "events", nil)
		first := seedEvents(t, database, hidden, 1, 0)
		if got := nextEventID(t, client, "events"); got != first {
			t.Fatalf("all-public baseline event = %d, want %d", got, first)
		}
		epoch := rig.served.socketAccess.Epoch()
		hideSocketProject(t, rig)
		fake.Set(fake.Now().Add(5 * time.Second))
		testwait.Receive(t, "the independent access refresh at five seconds", epoch)
		revokedID := seedEvents(t, database, hidden, 1, 0)
		publicID := seedEvents(t, database, public, 1, 0)
		for {
			_, event := nextEvent(t, client, "events")
			if event.ID == revokedID || event.IssueKey != nil && *event.IssueKey == hidden {
				t.Fatalf("lost-notice socket leaked hidden event %d after five seconds", event.ID)
			}
			if event.ID == publicID {
				break
			}
		}
	})
	t.Run("document_socket_closes_within_10s_without_notice", func(t *testing.T) {
		database := storetest.Open(t)
		seedPeople(t, database, "alice", "bob")
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		rig := newLiveSocketRig(t, testServerOptions{
			store: database, documentSocket: true, clock: fake, credentialCheck: time.Second,
		}, nil)
		issue := createPlainIssue(t, rig.handler, "VAULT")
		document := createIssueDocument(t, rig.handler, issue, "notes", "# Notes\n")
		server := httptest.NewServer(rig.handler)
		testcleanup.Add(t, server.Close)
		peer := openRigRoom(t, server, document.ID, asUser("bob"), "the lost-notice room reader")
		testwait.Receive(t, "initial room state", peer.Answers)
		hideSocketProject(t, rig)
		next := checkedThrough(t, rig.served, fake, opened.Add(time.Second), 4, time.Second, 1)
		fake.Set(next)
		awaitRoomDropped(t, "the lost-notice document socket within five seconds", peer)
	})
	t.Run("hung_viewer_refresh_stops_sending_within_10s", func(t *testing.T) {
		database := storetest.Open(t)
		seedPeople(t, database, "alice", "bob")
		gate := storetest.NewStatementGate()
		fake := clocktest.New(time.Now())
		rig := newLiveSocketRig(t, testServerOptions{
			store: tracePublicSocketStore(t, database, gate), clock: fake,
			liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
		}, nil)
		rig.served.socketCheckBound = 50 * time.Millisecond
		public := createPlainIssue(t, rig.handler, "OPEN")
		hidden := createPlainIssue(t, rig.handler, "VAULT")
		client := rig.dialBuild(t, "dev", asUser("bob"))
		subscribeEvents(t, client, "events", nil)
		first := seedEvents(t, database, public, 1, 0)
		if got := nextEventID(t, client, "events"); got != first {
			t.Fatalf("baseline event = %d, want %d", got, first)
		}
		hideSocketProject(t, rig)
		release := make(chan struct{})
		defer close(release)
		gate.Arm(func(query pgx.TraceQueryStartData) bool {
			return query.SQL == access.VisibleProjectsSQL
		}, func(ctx context.Context, _ *pgx.Conn) {
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
		rig.served.socketAccess.Invalidate()
		revokedID := seedEvents(t, database, hidden, 1, 0)
		frame := eventFeedFrame(t, client, "the end of the events subscription when viewer refresh hangs")
		if live, ok := frame.(LiveEventFrame); ok {
			t.Fatalf("socket sent event %s under stale viewer instead of failing closed; hidden=%d", live.ID, revokedID)
		}
		endedReasonOf(t, frame, "events")
	})
}
