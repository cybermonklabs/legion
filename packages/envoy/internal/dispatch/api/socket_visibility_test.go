package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASocketSendsNoRowItsRecipientMayNotRead(t *testing.T) {
	t.Parallel()
	for _, replay := range []bool{false, true} {
		name := "live"
		if replay {
			name = "replay"
		}
		t.Run(name, func(t *testing.T) {
			database := storetest.Open(t)
			seedPeople(t, database, "alice@example.com", "bob@example.com")
			rig := newLiveSocketRig(t, testServerOptions{
				store: database, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
			}, nil)
			public := createPlainIssue(t, rig.handler, "OPEN")
			hidden := createPlainIssue(t, rig.handler, "VAULT")
			hideSocketProject(t, rig)
			client := rig.dialBuild(t, "dev", asUser("bob@example.com"))
			since := eventHead(t, database)
			if !replay {
				subscribeEvents(t, client, "events", nil)
			}
			hiddenID := seedEvents(t, database, hidden, 1, 0)
			publicID := seedEvents(t, database, public, 1, 0)
			if replay {
				if start := subscribeEventsStart(t, client, "events", &since); !start.ReplayComplete {
					t.Fatalf("two-row replay is incomplete: %+v", start)
				}
			}
			for {
				_, event := nextEvent(t, client, "events")
				if event.ID == hiddenID || event.IssueKey != nil && *event.IssueKey == hidden {
					t.Fatalf("recipient received hidden event %d of %s", event.ID, hidden)
				}
				if event.ID == publicID {
					if event.IssueKey == nil || *event.IssueKey != public || event.Type != "seeded" {
						t.Fatalf("public sentinel = %+v, want seeded event %d of %s", event, publicID, public)
					}
					break
				}
			}
		})
	}
}

func TestAFrameDroppedAtAnAccessChangeIsReadAgainUnderTheRole(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	notices := newNoticeHub(database)
	held := &heldWrites{}
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, held.listen)
	public := createPlainIssue(t, rig.handler, "OPEN")
	hidden := createPlainIssue(t, rig.handler, "VAULT")
	client := rig.dialBuild(t, "dev", asUser("bob"))
	subscribeEvents(t, client, "events", nil)
	socket := rig.sockets(t, 1)[0]
	notices.run(t)
	held.hold(t)
	first := seedEvents(t, database, public, 1, 0)
	privateID := seedEvents(t, database, hidden, 1, 0)
	last := seedEvents(t, database, public, 1, 0)
	waitUntil(t, "two event frames queued behind the public write", func() bool {
		return held.waiting.Load() > 0 && len(socket.stream) == 2
	})
	epoch := rig.served.socketAccess.Epoch()
	hideSocketProject(t, rig)
	testwait.Receive(t, "the revoke to invalidate queued event frames", epoch)
	held.release()
	for _, want := range []int64{first, last} {
		if got := nextEventID(t, client, "events"); got != want {
			t.Fatalf("event after revoke = %d, want %d; hidden event is %d", got, want, privateID)
		}
	}
	sentinel := seedEvents(t, database, public, 1, 0)
	for {
		_, event := nextEvent(t, client, "events")
		if event.ID == privateID || event.IssueKey != nil && *event.IssueKey == hidden {
			t.Fatalf("recovered frame leaked hidden event %d of %s", event.ID, hidden)
		}
		if event.ID == sentinel {
			break
		}
	}
}

func TestAReplayReadBeforeARevokeIsReadAgainUnderTheRole(t *testing.T) {
	t.Parallel()
	const reader = "bob@example.com"
	database := storetest.Open(t)
	seedPeople(t, database, "alice", reader)
	gate := storetest.NewStatementGate()
	rig := newLiveSocketRig(t, testServerOptions{
		store: tracePublicSocketStore(t, database, gate), liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	public := createPlainIssue(t, rig.handler, "OPEN")
	revoked := createPlainIssue(t, rig.handler, "VAULT")
	hideSocketProject(t, rig)
	seedExec(t, database, "a private project that the reader never sees", `
		insert into projects (key, name, default_assignee, owner, visibility) values ('CELLAR', 'Cellar', 'alice', 'alice', 'private')
	`)
	seedMember(t, database, rig.served.deps, reader, "full", "VAULT")
	client := rig.dialBuild(t, "dev", asUser(reader))
	since := eventHead(t, database)
	revokedID := seedEvents(t, database, revoked, 1, 0)
	publicID := seedEvents(t, database, public, 1, 0)
	read, resume := make(chan struct{}, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return strings.Contains(query.SQL, "(select count(*) from (select 1 from events where id > $3 and id <= $1 order by id limit $4) as b) = $5")
	}, func(ctx context.Context, _ *pgx.Conn) {
		signalOnce(read)
		select {
		case <-resume:
		case <-ctx.Done():
		}
	})
	sendEventsSubscribe(t, client, "events", &since)
	testwait.Receive(t, "the replay to have read its events", read)
	accessWrite(t, database, "take the reader off VAULT", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.served.deps.Events, "VAULT", access.PrincipalPerson, reader, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	rig.served.socketAccess.Invalidate()
	release()
	if start := eventsStart(t, client, "events"); !start.ReplayComplete {
		t.Fatalf("the replay across the revoke left out events: %+v", start)
	}
	if got := nextEventID(t, client, "events"); got != publicID {
		t.Fatalf("the first event after the revoke = %d, want %d of OPEN; %d is of VAULT", got, publicID, revokedID)
	}
}

const (
	nothingPrivateBefore   = "nothing private before"
	insidersProjectBefore  = "a private project of the insider before"
	everyonesProjectBefore = "a private project of both before"
)

func TestAReplayFollowsAProjectThatTurnsPrivate(t *testing.T) {
	t.Parallel()
	for _, before := range []string{nothingPrivateBefore, insidersProjectBefore, everyonesProjectBefore} {
		for when, midway := range map[string]bool{"before its events are read": false, "in its second page": true} {
			for notice, lost := range map[string]bool{"with the notice": false, "with the notice lost": true} {
				t.Run(strings.Join([]string{before, when, notice}, ", "), func(t *testing.T) {
					t.Parallel()
					replayAcrossAPrivateTurn(t, before, midway, lost)
				})
			}
		}
	}
}

func replayAcrossAPrivateTurn(t *testing.T, before string, midway, noticeLost bool) {
	t.Helper()
	const insider, outsider = "alice", "bob@d.example"
	const block, blocksOfEach, heldAt = maxEventPage / 4, 5, maxEventPage + maxEventPage/8
	readers := []string{insider, outsider}
	database := storetest.Open(t)
	seedPeople(t, database, readers...)
	fake := clocktest.New(time.Now())
	answer := newPrivacyAnswer(t, fake)
	gate, writes, notices := storetest.NewStatementGate(), &heldWrites{}, newNoticeHub(database)
	rig := newLiveSocketRig(t, testServerOptions{
		store: tracePublicSocketStore(t, database, gate), notices: notices.hub, clock: fake, privacyAnswer: answer,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, writes.listen)
	public, turning := createPlainIssue(t, rig.handler, "OPEN"), createPlainIssue(t, rig.handler, "VAULT")
	giveVaultItsOwner(t, rig)
	if before != nothingPrivateBefore {
		seedExec(t, database, "a project private from the start", `
			insert into projects (key, name, default_assignee, owner, visibility) values ('CELLAR', 'Cellar', $1, $1, 'private')
		`, insider)
	}
	if before == everyonesProjectBefore {
		seedMember(t, database, rig.served.deps, outsider, "full", "CELLAR")
	}
	if err := answer.Check(t.Context(), database); err != nil || answer.HeldOpen() != (before == nothingPrivateBefore) {
		t.Fatalf("the check with %s: held open=%t, %v", before, answer.HeldOpen(), err)
	}
	since := eventHead(t, database)
	for range blocksOfEach {
		seedEvents(t, database, public, block, 0)
		seedEvents(t, database, turning, block, 0)
	}
	if !noticeLost {
		notices.runHeard(t)
	}
	resumed := make(chan struct{})
	resume := sync.OnceFunc(func() { close(resumed) })
	defer resume()
	// The relay ends the kept access too, once it reads an event beside a private project. Held, it leaves that to the
	// notice or to the refresh alone.
	var relayHeld atomic.Bool
	rig.served.eventRelay.aroundPage = func() func() {
		if relayHeld.Load() {
			<-resumed
		}
		return nil
	}

	clients := map[string]*socketClient{}
	for _, login := range readers {
		clients[login] = rig.dialBuild(t, "dev", asUser(login))
	}
	sockets := rig.sockets(t, len(readers))
	if midway {
		writes.holdAfter(t, 1+heldAt)
		for _, client := range clients {
			sendEventsSubscribe(t, client, "events", &since)
		}
		waitUntil(t, "each writer held in the second page", func() bool { return int(writes.waiting.Load()) == len(readers) })
		for _, socket := range sockets {
			writes.waitHeld(t, socket)
		}
	} else {
		for login, client := range clients {
			read := make(chan struct{}, 1)
			gate.Arm(func(query pgx.TraceQueryStartData) bool {
				return strings.Contains(query.SQL, "where e.id > $1 and e.id <= $2") && !strings.Contains(query.SQL, "$1 = 0 or exists")
			}, func(ctx context.Context, _ *pgx.Conn) {
				signalOnce(read)
				select {
				case <-resumed:
				case <-ctx.Done():
				}
			})
			sendEventsSubscribe(t, client, "events", &since)
			testwait.Receive(t, login+"'s replay to come to the read of its events", read)
		}
	}
	epoch, refresh := turnPrivateFromAnotherProcess(t, rig, fake, fake.Now(), answer, before == nothingPrivateBefore,
		func() { relayHeld.Store(true) })
	if noticeLost {
		if epochEnded(epoch) {
			t.Fatal("the server heard of the change, whose notice is lost, before its refresh")
		}
		passAccessRefreshAt(t, fake, refresh)
	}
	testwait.Receive(t, "the change to end the access that the sockets keep", epoch)
	resume()
	writes.release()
	last := seedEvents(t, database, public, 1, 0)

	type loggedEvent struct {
		ID     int64
		Public bool
	}
	rows, err := database.Pool.Query(t.Context(), `select id, issue_key is not distinct from $2 from events where id > $1 order by id`, since, public)
	if err != nil {
		t.Fatal(err)
	}
	logged, err := pgx.CollectRows(rows, pgx.RowToStructByPos[loggedEvent])
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]int64{}
	for index, event := range logged {
		want[insider] = append(want[insider], event.ID)
		if event.Public || midway && index < heldAt {
			want[outsider] = append(want[outsider], event.ID)
		}
	}
	for _, login := range readers {
		requireReplayThenLive(t, clients[login], login, since, last, want[login])
	}
}

func giveVaultItsOwner(t *testing.T, rig *liveSocketRig) {
	t.Helper()
	storetest.TurnRowSecurityOn(t, rig.database)
	accessWrite(t, rig.database, "give VAULT its owner", func(tx pgx.Tx) error {
		_, _, err := access.SetOwner(t.Context(), tx, rig.served.deps.Events, "VAULT", "alice", model.Actor{Kind: "user", ID: "alice"})
		return err
	})
}

// turnPrivateFromAnotherProcess makes VAULT private from another process, which holds the restriction's lock until every open answer has ended, so that rig learns of it as
// from a deployment's other replica. The first refresh after rig's start is still to come. beforeCommit runs once no
// refresh is due before the commit. It answers the access epoch at the commit and when the next refresh is due.
func turnPrivateFromAnotherProcess(
	t *testing.T, rig *liveSocketRig, fake *clocktest.Fake, started time.Time, answer *privacyanswer.Guard, first bool, beforeCommit func(),
) (epoch <-chan struct{}, refresh time.Time) {
	t.Helper()
	refresh = started.Add(socketAccessRefreshInterval)
	if first {
		// Between two refreshes, so that no refresh falls together with the commit.
		fake.Set(started.Add(socketAccessRefreshInterval / 2))
	} else {
		beforeCommit()
	}
	epoch = rig.served.socketAccess.Epoch()
	tx := beginRestriction(t, rig.database)
	if first {
		commit := fake.Now().Add(privacyanswer.ListenerLifetime + 5*time.Second)
		for ; refresh.Before(commit); refresh = refresh.Add(socketAccessRefreshInterval) {
			passAccessRefreshAt(t, fake, refresh)
			if err := answer.Check(t.Context(), rig.database); err != nil {
				t.Fatal(err)
			}
		}
		if answer.HeldOpen() {
			t.Fatal("this process holds the answer open at the end of the restriction's wait")
		}
		beforeCommit()
		epoch = rig.served.socketAccess.Epoch()
		fake.Set(commit)
	}
	if _, _, err := access.SetVisibility(t.Context(), tx, rig.served.deps.Events, "VAULT", model.ProjectPrivate,
		model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("turn VAULT private: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit that VAULT is private: %v", err)
	}
	return epoch, refresh
}

// beginRestriction is a transaction that holds the lock of a write which hides rows. The lock is refused while a
// transaction from before the switch of row security is open.
func beginRestriction(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	for {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err = store.RequireRowSecurity(t.Context(), tx); err == nil {
			t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
			return tx
		}
		_ = tx.Rollback(context.WithoutCancel(t.Context()))
		if !errors.Is(err, store.ErrRowSecurityNotReady) {
			t.Fatalf("take the lock of a restriction: %v", err)
		}
	}
}

func requireReplayThenLive(t *testing.T, client *socketClient, login string, since, last int64, want []int64) {
	t.Helper()
	if start := eventsStart(t, client, "events"); !start.ReplayComplete || start.Since != strconv.FormatInt(since, 10) {
		t.Errorf("%s's replay starts with %+v, want it complete from %d", login, start, since)
	}
	var got []int64
	for len(got) == 0 || got[len(got)-1] != last {
		got = append(got, nextEventID(t, client, "events"))
	}
	if slices.Equal(got, want) {
		return
	}
	without := func(events, others []int64) []int64 {
		return slices.DeleteFunc(slices.Clone(events), func(id int64) bool { return slices.Contains(others, id) })
	}
	t.Errorf("%s got %d events after %d, want %d once and in order; not for this reader: %v; missing: %v",
		login, len(got), since, len(want), without(got, want), without(want, got))
}

func TestAnOpenDocumentSocketClosesWhenItsProjectIsHidden(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	notices := newNoticeHub(database)
	fake := clocktest.New(time.Now())
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub, documentSocket: true, clock: fake, credentialCheck: time.Second,
	}, nil)
	public := createPlainIssue(t, rig.handler, "OPEN")
	hidden := createPlainIssue(t, rig.handler, "VAULT")
	publicDocument := createIssueDocument(t, rig.handler, public, "notes", "# Public\n")
	hiddenDocument := createIssueDocument(t, rig.handler, hidden, "notes", "# Hidden later\n")
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	closing := openRigRoom(t, server, hiddenDocument.ID, asUser("bob"), "the soon-hidden room reader")
	staying := openRigRoom(t, server, publicDocument.ID, asUser("bob"), "the public room reader")
	testwait.Receive(t, "the hidden room's initial state", closing.Answers)
	testwait.Receive(t, "the public room's initial state", staying.Answers)
	notices.run(t)
	epoch := rig.served.socketAccess.Epoch()
	hideSocketProject(t, rig)
	testwait.Receive(t, "the project revoke notice", epoch)
	awaitRoomDropped(t, "the hidden room on its access notice without a clock tick", closing)
	if err := staying.AskForDocument(); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the still-public room's state after the revoke", staying.Answers)
	requireRoomOpen(t, "the unrelated public room", staying)
}

func TestADocumentSocketAdmittedDuringAnAccessChangeClosesWithinTheBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	gate := storetest.NewStatementGate()
	fake := clocktest.New(time.Now())
	rig := newLiveSocketRig(t, testServerOptions{
		store: tracePublicSocketStore(t, database, gate), documentSocket: true, clock: fake, credentialCheck: time.Second,
	}, nil)
	issue := createPlainIssue(t, rig.handler, "VAULT")
	document := createIssueDocument(t, rig.handler, issue, "notes", "# Notes\n")
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	changed, resume := make(chan struct{}, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		if query.SQL != socketProjectAccessSQL || len(query.Args) != 2 || query.Args[0] != document.ID {
			return false
		}
		credential, ok := query.Args[1].([]byte)
		return ok && strings.Contains(string(credential), `"bob"`)
	}, func(ctx context.Context, _ *pgx.Conn) {
		signalOnce(changed)
		select {
		case <-resume:
		case <-ctx.Done():
		}
	})
	version := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + document.ID + "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
	arrived := make(chan int, 1)
	go func() {
		status, _, _ := documentSocketAnswer(t, version, asUser("bob"))
		arrived <- status
	}()
	testwait.Receive(t, "the revoke at admission's protected-row query", changed)
	hideSocketProject(t, rig)
	rig.served.socketAccess.Invalidate()
	release()
	if status := testwait.Receive(t, "the admission decision after the revoke", arrived); status != http.StatusNotFound {
		t.Fatalf("document admission after revoke answered %d, want 404", status)
	}
}

func TestASessionsNewUserOrProjectIsAnnouncedBeforeItsFrames(t *testing.T) {
	t.Parallel()
	for _, use := range []struct {
		name, person string
		projects     []string
	}{
		{name: "another person", person: "alice"},
		{name: "no person"},
		{name: "another held project", person: "bob@example.com", projects: []string{"VAULT"}},
	} {
		t.Run(use.name, func(t *testing.T) {
			sessionTransportWithholdsAfterUse(t, use.person, use.projects)
		})
	}
}

func TestSessionTransportStreamWithholdsAfterSecondPersonUsesSession(t *testing.T) {
	t.Parallel()
	sessionTransportWithholdsAfterUse(t, "alice", nil)
}

func TestSessionTransportStreamWithholdsAfterPersonlessCredentialUsesSession(t *testing.T) {
	t.Parallel()
	sessionTransportWithholdsAfterUse(t, "", nil)
}

func TestSessionTransportContinuedPublicSessionStreamsNothingOutsideProject(t *testing.T) {
	t.Parallel()
	sessionTransportWithholdsAfterUse(t, "bob@example.com", []string{"VAULT"})
}

func sessionTransportWithholdsAfterUse(t *testing.T, person string, projects []string) {
	t.Helper()
	database := storetest.Open(t)
	storetest.CompleteSessionHistory(t, database)
	seedPeople(t, database, "alice", "bob@example.com")
	source := agentstream.NewMemory()
	const replay = `{"v":1,"kind":"replay","text":"permitted"}`
	const denied = `{"v":1,"kind":"turn","text":"new credential's private frame"}`
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, agentStream: source, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	createPlainIssue(t, rig.handler, "OPEN")
	createPlainIssue(t, rig.handler, "VAULT")
	seedMember(t, database, rig.served.deps, "bob@example.com", "restricted", "OPEN")
	for _, session := range []string{plannerSessionID, reviewerSessionID} {
		if _, err := store.RecordSessionUse(t.Context(), database.Pool, store.SessionUse{
			Session: session, Person: "bob@example.com", Project: "OPEN", Projects: []string{"OPEN"}, Broker: true,
		}); err != nil {
			t.Fatal(err)
		}
		source.SetReplay(session, agentstream.Frame(replay))
	}
	client := rig.dialBuild(t, "dev", asUser("bob@example.com"))
	for _, view := range []struct{ sub, session string }{{"agent", plannerSessionID}, {"public", reviewerSessionID}} {
		client.subscribeAgent(t, view.sub, view.session)
		client.agentFrame(t, view.sub, "responder")
		if got := client.agentFrame(t, view.sub, "replay"); got != replay {
			t.Fatalf("initial permitted %s replay = %s, want %s", view.sub, got, replay)
		}
	}
	epoch := rig.served.socketAccess.Epoch()
	if _, err := store.RecordSessionUse(t.Context(), database.Pool, store.SessionUse{
		Session: plannerSessionID, Person: person, Projects: projects, Broker: true,
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-epoch:
		t.Fatal("the fixture delivered an access notice; this case requires a delayed notice")
	default:
	}
	source.Publish(plannerSessionID, agentstream.Frame(denied))
	frame := client.next(t, "the first response to the changed session credential")
	endedReasonOf(t, frame, "agent")
	const sentinel = `{"v":1,"kind":"turn","text":"unrelated public session still streams"}`
	source.Publish(reviewerSessionID, agentstream.Frame(sentinel))
	if got := client.agentFrame(t, "public", "frame"); got != sentinel {
		t.Fatalf("unrelated public session frame = %s, want %s", got, sentinel)
	}
}

func hideSocketProject(t *testing.T, rig *liveSocketRig) {
	t.Helper()
	deps := rig.served.deps
	deps.Store = rig.database
	makeMessageProjectPrivate(t, deps)
}
