package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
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

func newPrivacyAnswer(t *testing.T, fake *clocktest.Fake) *privacyanswer.Guard {
	t.Helper()
	server, uri := testnats.Start(t)
	createPrivacyAnswerBucket(t, uri)
	return privacyAnswerOn(t, server, fake)
}

func createPrivacyAnswerBucket(t *testing.T, uri string) {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	testnats.CreateKeyValueOn(t, conn, &natsgo.KeyValueConfig{Bucket: bus.PrivacyAnswerBucket, Storage: natsgo.MemoryStorage})
}

func privacyAnswerOn(t *testing.T, server *testnats.Server, fake *clocktest.Fake) *privacyanswer.Guard {
	t.Helper()
	uri := server.URL()
	client, err := envoybus.ConnectPrivacyAnswer("socket-access-test", []string{uri}, testnats.SeedOnly(""))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the privacy-answer connection to close", client.Close) })
	testwait.Eventually(t, "the privacy-answer connection to connect", client.Connected)
	return &privacyanswer.Guard{Client: client, Clock: clocktest.TimeoutsAtGiveUp(t, fake)}
}

func requireHeldOpen(t *testing.T, answer *privacyanswer.Guard, database *store.Store) {
	t.Helper()
	if err := answer.Check(t.Context(), database); err != nil || !answer.HeldOpen() {
		t.Fatalf("the check with nothing restricted: held open=%t, %v", answer.HeldOpen(), err)
	}
}

func passAccessRefresh(t *testing.T, fake *clocktest.Fake) {
	t.Helper()
	due := fake.Now().Add(socketAccessRefreshInterval)
	awaitArmedAt(t, fake, "the socket access refresh", due)
	fake.Set(due)
	awaitArmedAt(t, fake, "the socket access refresh after this one", due.Add(socketAccessRefreshInterval))
}

func TestAnOpenSocketReadsNothingOfItsOwnWhileNothingIsPrivate(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		testAnOpenLiveSocketReadsNoViewer(t, func(t *testing.T, fake *clocktest.Fake) (*privacyanswer.Guard, func(*store.Store) *store.Store) {
			return newPrivacyAnswer(t, fake), keepStore
		})
	})
	t.Run("live, before the hub has a bucket for the answer", func(t *testing.T) {
		t.Parallel()
		testAnOpenLiveSocketReadsNoViewer(t, func(t *testing.T, fake *clocktest.Fake) (*privacyanswer.Guard, func(*store.Store) *store.Store) {
			server, _ := testnats.Start(t)
			return privacyAnswerOn(t, server, fake), keepStore
		})
	})
	t.Run("live, while the hub is away for longer than an answer is held", func(t *testing.T) {
		t.Parallel()
		testAnOpenLiveSocketReadsNoViewer(t, func(t *testing.T, fake *clocktest.Fake) (*privacyanswer.Guard, func(*store.Store) *store.Store) {
			answer := newPrivacyAnswer(t, fake)
			return answer, func(database *store.Store) *store.Store {
				answer.Client.Close()
				return database
			}
		})
	})
	t.Run("document", testAnOpenDocumentSocketReadsItsRoomAtTheOpenPace)
}

func testAnOpenDocumentSocketReadsItsRoomAtTheOpenPace(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	answer := newPrivacyAnswer(t, fake)
	rig := newPrivateDocumentRig(t, testServerOptions{documentSocket: true, clock: fake, credentialCheck: check, privacyAnswer: answer})
	seedExec(t, rig.database, "leave no project private", `update projects set visibility = 'public'`)
	requireHeldOpen(t, answer, rig.database)
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	version := strconv.Itoa(pmdoc.SchemaVersion())
	peer := docstest.Dial(t, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/doc/"+rig.private.document+"?schema_version="+version,
		http.Header{"X-Dispatch-User": {listedPerson}}, rig.private.document, crdt.New())
	if _, err := peer.AwaitAuthentication(t, version); err != nil {
		t.Fatalf("authenticate the socket: %v", err)
	}
	started := rig.served.roomReadsStarted.Load()
	reaching := checkedThrough(t, rig.served, fake, opened.Add(check), int(openRoomReadInterval/check)-1, check, 1)
	if reads := rig.served.roomReadsStarted.Load() - started; reads != 0 {
		t.Fatalf("the checks before %s had passed since the upgrade started %d project reads, want none", openRoomReadInterval, reads)
	}
	fake.Set(reaching)
	testwait.Eventually(t, "the project read at the open pace", func() bool { return rig.served.roomReadsStarted.Load()-started == 1 })
	select {
	case <-peer.Ended:
		t.Fatal("the socket closed with nothing private")
	default:
	}
}

func TestAnOpenSocketStaysWhileOnlyTheMessageServerAnswers(t *testing.T) {
	t.Parallel()
	testAnOpenLiveSocketReadsNoViewer(t, func(t *testing.T, fake *clocktest.Fake) (*privacyanswer.Guard, func(*store.Store) *store.Store) {
		return newPrivacyAnswer(t, fake), func(database *store.Store) *store.Store {
			pool := storetest.Traced(t, database.Pool, storetest.NewStatementGate(), nil)
			pool.Close()
			return &store.Store{Pool: pool}
		}
	})
}

func keepStore(database *store.Store) *store.Store { return database }

// testAnOpenLiveSocketReadsNoViewer checks the answer at each tick, as Guard.Run does, for a minute. From the first tick
// on, the checks read the store that lose answers.
func testAnOpenLiveSocketReadsNoViewer(t *testing.T, newAnswer func(*testing.T, *clocktest.Fake) (*privacyanswer.Guard, func(*store.Store) *store.Store)) {
	t.Helper()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	gate := storetest.NewStatementGate()
	fake := clocktest.New(time.Now())
	answer, lose := newAnswer(t, fake)
	checked := database
	rig := newLiveSocketRig(t, testServerOptions{
		store: tracePublicSocketStore(t, database, gate), clock: fake, privacyAnswer: answer,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	issue := createPlainIssue(t, rig.handler, "OPEN")
	check := func() {
		t.Helper()
		if err := answer.Check(t.Context(), checked); !answer.HeldOpen() {
			t.Fatalf("the check with nothing restricted holds nothing open: %v", err)
		}
	}
	check()
	client := rig.dialBuild(t, "dev", asUser("bob"))
	subscribeEvents(t, client, "events", nil)
	first := seedEvents(t, database, issue, 1, 0)
	if got := nextEventID(t, client, "events"); got != first {
		t.Fatalf("baseline event = %d, want %d", got, first)
	}
	var reads atomic.Int32
	release := make(chan struct{})
	defer close(release)
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return query.SQL == access.VisibleProjectsSQL
	}, func(ctx context.Context, _ *pgx.Conn) {
		reads.Add(1)
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	epoch := rig.served.socketAccess.Epoch()
	checked = lose(database)
	for range int(time.Minute / socketAccessRefreshInterval) {
		passAccessRefresh(t, fake)
		check()
	}
	if epochEnded(epoch) {
		t.Error("a minute with nothing restricted ended the socket's kept access")
	}
	last := seedEvents(t, database, issue, 1, 0)
	if got := nextEventID(t, client, "events"); got != last {
		t.Fatalf("event after a minute behind a held viewer read = %d, want %d", got, last)
	}
	if n := reads.Load(); n != 0 {
		t.Errorf("the open socket read its viewer %d times, want none", n)
	}
}

func TestAnOpenSocketFindsANewProjectAtOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	notices := newNoticeHub(database)
	fake := clocktest.New(time.Now())
	answer := newPrivacyAnswer(t, fake)
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub, clock: fake, privacyAnswer: answer,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	createPlainIssue(t, rig.handler, "OPEN")
	notices.run(t)
	requireHeldOpen(t, answer, database)
	client := rig.dialBuild(t, "dev", asUser("bob"))
	subscribeEvents(t, client, "events", nil)
	socket := rig.sockets(t, 1)[0]
	sees := func() ([]string, <-chan struct{}) {
		t.Helper()
		reader, epoch, err := rig.served.liveSocketReader(t.Context(), socket)
		if err != nil {
			t.Fatal(err)
		}
		return reader.Viewer.Sees, epoch
	}
	before, epoch := sees()
	if !slices.Contains(before, "OPEN") || slices.Contains(before, "LATER") {
		t.Fatalf("the socket sees %v before LATER is made, want OPEN alone", before)
	}
	requireTaken(t, "make a project beside the open socket", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": "LATER", "name": "Later"}, "alice"), http.StatusCreated)
	testwait.Receive(t, "the new project's notice to end the kept access", epoch)
	if after, _ := sees(); !slices.Contains(after, "LATER") {
		t.Errorf("the socket sees %v once LATER is made, want it there with no refresh", after)
	}
}

func TestARestrictionThatACheckFindsEndsTheKeptAccess(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	fake := clocktest.New(time.Now())
	answer := newPrivacyAnswer(t, fake)
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, clock: fake, privacyAnswer: answer,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	public := createPlainIssue(t, rig.handler, "OPEN")
	hidden := createPlainIssue(t, rig.handler, "VAULT")
	requireHeldOpen(t, answer, database)
	client := rig.dialBuild(t, "dev", asUser("bob"))
	subscribeEvents(t, client, "events", nil)
	first := seedEvents(t, database, hidden, 1, 0)
	if got := nextEventID(t, client, "events"); got != first {
		t.Fatalf("all-public baseline event = %d, want %d", got, first)
	}
	epoch := rig.served.socketAccess.Epoch()
	seedExec(t, database, "make VAULT private with no event and no notice", `update projects set visibility = 'private' where key = 'VAULT'`)
	if err := answer.Check(t.Context(), database); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the check's restriction to end the kept access", epoch)
	epoch = rig.served.socketAccess.Epoch()
	passAccessRefresh(t, fake)
	testwait.Receive(t, "the refresh to end the kept access again once something is restricted", epoch)
	revoked := seedEvents(t, database, hidden, 1, 0)
	last := seedEvents(t, database, public, 1, 0)
	if got := nextEventID(t, client, "events"); got != last {
		t.Fatalf("the next event for bob = %d, want %d of OPEN and not %d of VAULT", got, last, revoked)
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
