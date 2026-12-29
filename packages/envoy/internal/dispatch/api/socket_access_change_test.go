package api

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)


type accessReads struct {
	viewers atomic.Int32
	down    atomic.Bool
}

func (r *accessReads) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	viewer := data.SQL == access.VisibleProjectsSQL
	if viewer {
		r.viewers.Add(1)
	}
	if r.down.Load() && (viewer || strings.Contains(data.SQL, privacyanswer.RequiredSQL)) {
		_ = conn.Close(ctx)
	}
	return ctx
}

func (*accessReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func newPrivacyAnswer(t *testing.T, fake *clocktest.Fake) *privacyanswer.Guard {
	t.Helper()
	return &privacyanswer.Guard{Clock: clocktest.TimeoutsAtGiveUp(t, fake)}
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

// accessRig is a live socket server with the public projects OPEN and VAULT, on a clock that the test moves.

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

func TestAFeedWhoseReaderCannotBeReadOnceLosesNoEvent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	notices := newNoticeHub(database)
	reads := &failedViewerReads{person: "bob"}
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub, tracer: reads, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	public := createPlainIssue(t, rig.handler, "OPEN")
	hidden := createPlainIssue(t, rig.handler, "VAULT")
	client := rig.dialBuild(t, "dev", asUser("bob"))
	subscribeEvents(t, client, "events", nil)
	notices.run(t)
	seen := seedEvents(t, database, public, 1, 0)
	if got := nextEventID(t, client, "events"); got != seen {
		t.Fatalf("event while VAULT is public = %d, want %d", got, seen)
	}
	reads.armed.Store(true)
	epoch := rig.served.socketAccess.Epoch()
	hideSocketProject(t, rig)
	testwait.Receive(t, "the access notice", epoch)
	hiddenID := seedEvents(t, database, hidden, 1, 0)
	unread := seedEvents(t, database, public, 1, 0)
	if reason := client.endedAs(t, "events"); reason != liveEndedBehind {
		t.Fatalf("the feed of an unread reader ended as %q, want %q", reason, liveEndedBehind)
	}
	if reads.reads.Load() == 0 {
		t.Fatal("control: no read of bob's access failed")
	}
	reads.armed.Store(false)
	if start := subscribeEventsStart(t, client, "events", &seen); !start.ReplayComplete {
		t.Fatalf("the replay after the feed ended is incomplete: %+v", start)
	}
	if got := nextEventID(t, client, "events"); got != unread {
		t.Fatalf("the first event of the new feed = %d, want %d; the hidden event is %d", got, unread, hiddenID)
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

type accessChangesInReads struct {
	match  func(pgx.TraceQueryStartData) bool
	change func()
	left   atomic.Int32
	reads  atomic.Int32
}

func (c *accessChangesInReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if c.match(query) {
		c.reads.Add(1)
		if c.left.Add(-1) >= 0 {
			c.change()
		}
	}
	return ctx
}

func (*accessChangesInReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestASocketsReadsEndAfterTheLastOfManyAccessChanges(t *testing.T) {
	t.Parallel()
	const changes = 6
	open := func(t *testing.T, options testServerOptions, match func(pgx.TraceQueryStartData) bool) (*liveSocketRig, *accessChangesInReads, string) {
		t.Helper()
		database := storetest.Open(t)
		seedPeople(t, database, "alice", "bob")
		reads := &accessChangesInReads{match: match}
		options.store, options.clock = tracePublicSocketStore(t, database, reads), clocktest.New(time.Now())
		options.liveSocketPingClock, options.liveSocketClock = clocktest.Held(), clocktest.Held()
		rig := newLiveSocketRig(t, options, nil)
		rig.served.socketCheckBound = time.Hour
		reads.change = rig.served.socketAccess.Invalidate
		issue := createPlainIssue(t, rig.handler, "OPEN")
		createPlainIssue(t, rig.handler, "VAULT")
		hideSocketProject(t, rig)
		return rig, reads, issue
	}
	requireReads := func(t *testing.T, reads *accessChangesInReads, most int32) {
		t.Helper()
		if left := reads.left.Load(); left > 0 {
			t.Fatalf("%d of %d changes of access fell in no read", left, changes)
		}
		n := reads.reads.Load()
		t.Logf("%d reads across %d changes of access, at most %d wanted", n, changes, most)
		if n > most {
			t.Errorf("%d reads across %d changes of access, want at most %d", n, changes, most)
		}
	}
	t.Run("events", func(t *testing.T) {
		t.Parallel()
		rig, reads, issue := open(t, testServerOptions{}, func(query pgx.TraceQueryStartData) bool {
			return strings.Contains(query.SQL, "where e.id = any($1::bigint[]) and ")
		})
		client := rig.dialBuild(t, "dev", asUser("bob"))
		subscribeEvents(t, client, "events", nil)
		first := seedEvents(t, rig.database, issue, 1, 0)
		if got := nextEventID(t, client, "events"); got != first {
			t.Fatalf("event before the changes = %d, want %d", got, first)
		}
		reads.reads.Store(0)
		reads.left.Store(changes)
		const events = 4
		last := seedEvents(t, rig.database, issue, events, 0)
		for id := last - events + 1; id <= last; id++ {
			if got := nextEventID(t, client, "events"); got != id {
				t.Fatalf("event across the changes = %d, want %d", got, id)
			}
		}
		requireReads(t, reads, changes+events)
	})
	t.Run("agent", func(t *testing.T) {
		t.Parallel()
		source := agentstream.NewMemory()
		source.SetReplay(plannerSessionID, agentstream.Frame(`{"v":1,"kind":"replay"}`))
		content := access.SessionContentClause("$1::text", "$2")
		rig, reads, _ := open(t, testServerOptions{agentStream: source}, func(query pgx.TraceQueryStartData) bool {
			return strings.Contains(query.SQL, content)
		})
		if _, err := store.RecordSessionUse(t.Context(), rig.database.Pool, store.SessionUse{
			Session: plannerSessionID, Person: "bob", Project: "OPEN", Projects: []string{"OPEN"}, Broker: true,
		}); err != nil {
			t.Fatal(err)
		}
		client := rig.dialBuild(t, "dev", asUser("bob"))
		client.subscribeAgent(t, "agent", plannerSessionID)
		client.agentFrame(t, "agent", "responder")
		client.agentFrame(t, "agent", "replay")
		turn := func(n int) {
			t.Helper()
			want := `{"v":1,"kind":"turn","text":"` + strconv.Itoa(n) + `"}`
			source.Publish(plannerSessionID, agentstream.Frame(want))
			if got := client.agentFrame(t, "agent", "frame"); got != want {
				t.Fatalf("agent frame = %s, want %s", got, want)
			}
		}
		turn(0)
		reads.reads.Store(0)
		reads.left.Store(changes)
		turn(1)
		turn(2)
		requireReads(t, reads, 2*changes+4)
		// The frame's relay and its writer each read once where no access changes.
		settled := reads.reads.Load()
		turn(3)
		if n := reads.reads.Load() - settled; n != 2 {
			t.Errorf("a frame after the last change cost %d reads, want 2", n)
		}
	})
	t.Run("document", func(t *testing.T) {
		t.Parallel()
		rig, reads, issue := open(t, testServerOptions{documentSocket: true, credentialCheck: time.Hour}, func(query pgx.TraceQueryStartData) bool {
			if query.SQL != socketProjectAccessSQL {
				return false
			}
			credential, ok := query.Args[1].([]byte)
			return ok && strings.Contains(string(credential), `"bob"`)
		})
		document := createIssueDocument(t, rig.handler, issue, "notes", "# Notes\n")
		server := httptest.NewServer(rig.handler)
		testcleanup.Add(t, server.Close)
		writer := openRigRoom(t, server, document.ID, asUser("alice"), "the room's writer")
		reader := openRigRoom(t, server, document.ID, asUser("bob"), "the room's reader")
		testwait.Receive(t, "the writer's initial room state", writer.Answers)
		testwait.Receive(t, "the reader's initial room state", reader.Answers)
		paragraph := func(marker string) {
			t.Helper()
			(&syncedPeer{conn: writer, doc: writer.Doc}).appendParagraph(t, marker)
			if err := reader.AwaitText(t, func(peer *docstest.Peer) string {
				if strings.Contains(renderDocument(t, peer.Doc), marker) {
					return marker
				}
				return ""
			}, marker); err != nil {
				t.Fatalf("the paragraph %q: %v", marker, err)
			}
		}
		reads.reads.Store(0)
		paragraph("Before the changes.")
		paragraph("Still before the changes.")
		both := reads.reads.Load()
		reads.reads.Store(0)
		reads.left.Store(changes)
		paragraph("Across the changes.")
		paragraph("After the changes.")
		requireRoomOpen(t, "the reader's document socket", reader)
		// Each change can cost one more read in the socket's writer and one in its check of the room. A frame of the
		// paragraph before the changes can be read after them, and one paragraph costs no more than both did.
		requireReads(t, reads, 2*both+2*changes)
	})
}

// openStream is a route that streams the rows of bob's own run on an issue of VAULT, each as it is written.
type openStream struct {
	name string
	open func(t *testing.T, rig *liveSocketRig, issue string) (target string, write func(text string))
}

var openStreams = []openStream{
	{"a definition", func(t *testing.T, rig *liveSocketRig, issue string) (string, func(string)) {
		id := uuid.NewString()
		seedExec(t, rig.database, "bob's definition", `insert into definitions (id, person, ask_id, project, words, attempts, started_at, heartbeat_at)
			values ($1, 'bob@example.com', $2::uuid, 'VAULT', '{handbook}', 1, now(), now())`, id, openStreamAsk(t, rig, issue))
		return "/api/v1/definitions/" + id + "/stream", func(text string) {
			seedExec(t, rig.database, "a draft of bob's definition", `update definitions set heartbeat_at = now(),
				draft = jsonb_build_object('definitions', jsonb_build_array(jsonb_build_object('words', 'handbook', 'meaning', $2::text)))
				where id = $1`, id, text)
		}
	}},
	{"a going request", func(t *testing.T, rig *liveSocketRig, _ string) (string, func(string)) {
		id := uuid.NewString()
		seedExec(t, rig.database, "bob's going request", `insert into going_requests (id, author, project, words, ends_at)
			values ($1, '{"kind":"user","id":"bob@example.com"}', 'VAULT', 'What changed?', now() + interval '1 hour')`, id)
		return "/api/v2/going-requests/" + id + "/stream", func(text string) {
			// The server's worker writes frames of the request too, each under the request's row.
			if err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `select from going_requests where id = $1::uuid for update`, id); err != nil {
					return err
				}
				_, err := tx.Exec(t.Context(), `insert into going_events (request_id, sequence, name, data)
					select $1::uuid, coalesce(max(sequence), 0) + 1, 'text', jsonb_build_object('text', $2::text)
					from going_events where request_id = $1::uuid`, id, text)
				return err
			}); err != nil {
				t.Fatalf("seed a frame of bob's going request: %v", err)
			}
		}
	}},
	{"a going run", func(t *testing.T, rig *liveSocketRig, issue string) (string, func(string)) {
		id := uuid.NewString()
		seedExec(t, rig.database, "bob's going run", `insert into going_runs
			(id, author_login, words, context, conversation_id, level, mode, state, shape)
			values ($1, 'bob@example.com', 'What changed?', jsonb_build_object('project', 'VAULT', 'issue', $2::text), $1, 'fast', 'ask', 'working', 1)`,
			id, issue)
		return commandBarRuns + "/" + id + "/events", func(text string) {
			seedExec(t, rig.database, "a frame of bob's going run", `insert into going_run_events (run_id, sequence, name, data)
				select $1::uuid, coalesce(max(sequence), 0) + 1, 'text', jsonb_build_object('delta', $2::text)
				from going_run_events where run_id = $1::uuid`, id, text)
			rig.served.goingRunEvents.NotifyRunChanged(id)
		}
	}},
	{"a rewrite", func(t *testing.T, rig *liveSocketRig, issue string) (string, func(string)) {
		id := openStreamAsk(t, rig, issue)
		seedExec(t, rig.database, "bob's rewrite", `insert into ask_rewrites (ask_id, run, state, asked_by, original)
			values ($1, gen_random_uuid(), 'rewriting', '{"kind":"user","id":"bob@example.com"}', '{"body":"Which one?"}')`, id)
		return "/api/v2/asks/" + id + "/rewrites/stream", func(text string) {
			seedExec(t, rig.database, "a draft of bob's rewrite", `update ask_rewrites set heartbeat_at = now(), draft = $2 where ask_id = $1`, id, text)
		}
	}},
}

func openStreamAsk(t *testing.T, rig *liveSocketRig, issue string) string {
	t.Helper()
	asked := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": "Which one?", "options": []map[string]string{{"label": "This"}, {"label": "That"}},
	}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask on %s: status=%d body=%s", issue, asked.Code, asked.Body.String())
	}
	return decodeBody[struct{ ID string }](t, asked).ID
}

// openStreamFrames opens target as bob and answers its frames, on a channel that closes where the stream ends.
func openStreamFrames(t *testing.T, rig *liveSocketRig, target string) <-chan string {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+rig.host+target, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Dispatch-User", "bob@example.com")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("open %s: %v", target, err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("open %s: status=%d", target, response.StatusCode)
	}
	frames := make(chan string, 16)
	read := make(chan struct{})
	go func() {
		defer close(read)
		defer close(frames)
		var frame strings.Builder
		for lines := bufio.NewScanner(response.Body); lines.Scan(); {
			if line := lines.Text(); line != "" {
				frame.WriteString(line + "\n")
				continue
			}
			frames <- frame.String()
			frame.Reset()
		}
	}()
	testcleanup.Add(t, func() {
		_ = response.Body.Close()
		<-read
	})
	return frames
}

// openStreamSends polls the stream until it sends text, or ends without it.
func openStreamSends(t *testing.T, fake *clocktest.Fake, name string, frames <-chan string, text string) bool {
	t.Helper()
	return testwait.Until(t, "the stream of "+name+" to send "+strconv.Quote(text)+" or to end", func() (sent, settled bool) {
		select {
		case frame, open := <-frames:
			sent = strings.Contains(frame, text)
			return sent, sent || !open
		default:
			fake.Advance(draftStreamPoll)
			return false, false
		}
	})
}

func TestAnOpenStreamFollowsAnAccessChange(t *testing.T) {
	t.Parallel()
	by := model.Actor{Kind: "user", ID: "alice"}
	for _, change := range []struct {
		name          string
		listed        []string
		private, sees bool
		make          func(*testing.T, *liveSocketRig)
	}{
		{name: "bob is taken off the list", listed: []string{"bob@example.com", "carol@example.com"}, private: true, make: func(t *testing.T, rig *liveSocketRig) {
			unlistFromVault(t, rig, "bob@example.com", by)
		}},
		{name: "carol is taken off the list", listed: []string{"bob@example.com", "carol@example.com"}, private: true, sees: true, make: func(t *testing.T, rig *liveSocketRig) {
			unlistFromVault(t, rig, "carol@example.com", by)
		}},
		{name: "VAULT turns private", make: hideSocketProject},
		{name: "VAULT turns private with bob on its list", listed: []string{"bob@example.com"}, sees: true, make: hideSocketProject},
	} {
		for _, lost := range []bool{false, true} {
			name := change.name
			if lost {
				name += ", and its notice is lost"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				database := storetest.Open(t)
				seedPeople(t, database, "alice", "bob@example.com", "carol@example.com")
				notices := newNoticeHub(database)
				fake := clocktest.New(time.Now())
				rig := newLiveSocketRig(t, testServerOptions{store: database, notices: notices.hub, clock: fake, goingStreamPollClock: fake}, nil)
				issue := createPlainIssue(t, rig.handler, "VAULT")
				deps := rig.served.deps
				deps.Store = database
				for _, person := range change.listed {
					seedMember(t, database, deps, person, "full", "VAULT")
				}
				if change.private {
					hideSocketProject(t, rig)
				}
				if !lost {
					notices.run(t)
				}
				writes, frames := map[string]func(string){}, map[string]<-chan string{}
				for _, stream := range openStreams {
					target, write := stream.open(t, rig, issue)
					write("before the change")
					writes[stream.name], frames[stream.name] = write, openStreamFrames(t, rig, target)
					if !openStreamSends(t, fake, stream.name, frames[stream.name], "before the change") {
						t.Fatalf("the stream of %s ended before the change", stream.name)
					}
				}
				epoch := rig.served.socketAccess.Epoch()
				change.make(t, rig)
				if lost {
					fake.Advance(socketAccessRefreshInterval)
				}
				testwait.Receive(t, "the end of the access that the streams opened with", epoch)
				for _, stream := range openStreams {
					writes[stream.name]("after the change")
					if sent := openStreamSends(t, fake, stream.name, frames[stream.name], "after the change"); sent != change.sees {
						t.Errorf("the open stream of %s sent bob what was written after the change = %t, want %t", stream.name, sent, change.sees)
					}
				}
			})
		}
	}
}

func unlistFromVault(t *testing.T, rig *liveSocketRig, person string, by model.Actor) {
	t.Helper()
	accessWrite(t, rig.database, "take "+person+" off VAULT's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.served.deps.Events, "VAULT", access.PrincipalPerson, person, by)
		return err
	})
}

func TestAnOpenRunStreamReadsNoViewerWhileNothingIsPrivate(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob@example.com")
	notices := newNoticeHub(database)
	reads := &failedViewerReads{person: "bob@example.com"}
	fake := clocktest.New(time.Now())
	answer := newPrivacyAnswer(t, fake)
	rig := newLiveSocketRig(t, testServerOptions{store: database, notices: notices.hub, clock: fake, tracer: reads, privacyAnswer: answer}, nil)
	issue := createPlainIssue(t, rig.handler, "VAULT")
	requireHeldOpen(t, answer, database)
	notices.run(t)
	for _, stream := range openStreams {
		if stream.name != "a going run" && stream.name != "a rewrite" {
			continue
		}
		reads.armed.Store(false)
		target, write := stream.open(t, rig, issue)
		write("before the notice")
		frames := openStreamFrames(t, rig, target)
		if !openStreamSends(t, fake, stream.name, frames, "before the notice") {
			t.Fatalf("the stream of %s ended before the notice", stream.name)
		}
		reads.armed.Store(true)
		epoch := rig.served.socketAccess.Epoch()
		notifyChannel(t, database, store.AccessChangedChannel, "")
		testwait.Receive(t, "the notice of an access change", epoch)
		write("after the notice")
		if !openStreamSends(t, fake, stream.name, frames, "after the notice") {
			t.Errorf("the open stream of %s ended at a notice while nothing is private", stream.name)
		}
	}
	if n := reads.reads.Load(); n != 0 {
		t.Errorf("the open streams read bob's access %d times while nothing is private, want never", n)
	}
}
