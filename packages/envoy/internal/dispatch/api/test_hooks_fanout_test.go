//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// holdTestHookLock is a process that is alive but never acknowledges a test hook: a connection of
// its own holding the lock a process with the hooks on holds, keyed as each process keys it, by
// its own backend pid, and listening on nothing. It answers that key; the lock goes when the
// returned connection closes, as a killed process's goes with its connection.
func holdTestHookLock(t *testing.T, database *store.Store) (*pgx.Conn, int32) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("open the silent process's connection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	key := int32(conn.PgConn().PID())
	if _, err := conn.Exec(ctx, `select pg_advisory_lock($1, $2)`, testHookLockNamespace, key); err != nil {
		t.Fatalf("take the silent process's test-hook lock: %v", err)
	}
	return conn, key
}

// startTestHookCall sends the disconnect hook, which acts on every process holding the test-hook
// lock, from a goroutine of its own, and answers the channel its answer comes on. The request
// carries the test's context, which ends as the test does, so a call still waiting then ends with
// it, and the test's cleanup waits for that goroutine to return.
func startTestHookCall(t *testing.T, handler http.Handler) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/live/_test/disconnect", nil, "alice").WithContext(t.Context())
	answered := make(chan *httptest.ResponseRecorder, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	t.Cleanup(func() { testwait.Receive(t, "the test hook's call to return", returned) })
	return answered
}

// requireHookUnanswered fails the test at once when the hook call whose answer comes on answered
// has answered; while says what the call should still be waiting for. It reads the channel
// without waiting: the caller has proven by then that only a defect lets the call answer.
func requireHookUnanswered(t *testing.T, answered <-chan *httptest.ResponseRecorder, while string) {
	t.Helper()
	select {
	case response := <-answered:
		t.Fatalf("the hook answered %d %s: %s", response.Code, while, response.Body.String())
	default:
	}
}

// awaitHookWaitingOnOthers waits until the hook call whose answer comes on answered holds this
// process's own acknowledgement (testHookFanout.waiting): from then on it waits on the other
// processes holding the test-hook lock alone. The call armed its timeout on the server's clock as
// it began, before it waited for this process's listener to hold its lock and sent itself, so its
// own acknowledgement says that timeout is armed too. The wait fails at once should the call
// answer instead.
func awaitHookWaitingOnOthers(t *testing.T, served *server, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	hooks := served.hooks.fanout
	testwait.Until(t, "the hook call to hold this process's own acknowledgement", func() (string, bool) {
		requireHookUnanswered(t, answered, "while another process still owed its acknowledgement")
		hooks.mu.Lock()
		defer hooks.mu.Unlock()
		for _, wait := range hooks.waiting {
			if _, acked := wait.acks[hooks.key]; acked && hooks.key != 0 {
				return "the call holds lock key " + strconv.Itoa(int(hooks.key)) + "'s acknowledgement", true
			}
		}
		return fmt.Sprintf("own lock key %d; %d call(s) waiting, none holding its acknowledgement", hooks.key, len(hooks.waiting)), false
	})
}

// awaitHookTimersAt waits until at least n timers due at at are pending on fake, the server's
// clock, and fails at once should the hook call whose answer comes on answered answer first. what
// names the timer the test waits to see armed.
func awaitHookTimersAt(t *testing.T, fake *clocktest.Fake, answered <-chan *httptest.ResponseRecorder, what string, at time.Time, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s: %d timer(s) armed for %s on the server's clock", what, n, at.Format(time.RFC3339Nano)), func() ([]time.Time, bool) {
		requireHookUnanswered(t, answered, "while waiting for "+what)
		armed := fake.Armed()
		return armed, timersAt(armed, at) >= n
	})
}

// timersAt counts the deadlines of armed that fall at at.
func timersAt(armed []time.Time, at time.Time) int {
	n := 0
	for _, deadline := range armed {
		if deadline.Equal(at) {
			n++
		}
	}
	return n
}

// A hook answers only once every process holding the test-hook lock has acted, so a process that
// holds it and never acknowledges is reported rather than passed over: the caller answers
// 504 TEST_HOOK_TIMEOUT once its timeout (testHookTimeout) has run out, naming that process's key,
// and not before. The timeout and the call's poll of the held locks run on the server's clock, a
// fake that stands still until the test moves it. Once the call holds this process's own
// acknowledgement, and so waits on the silent process alone, and has armed its first poll, the
// test moves the fake to a nanosecond before the timeout. The poll that move fires finds the
// silent process's lock still held, and the call goes round still waiting and arms its next poll
// for the timeout's own moment, beside the timeout: a call that gave up before its timeout answers
// instead, which the wait for that poll fails on at once. Only the move to the timeout itself
// brings the answer.
func TestATestHookNamesTheProcessThatNeverAcknowledged(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	started := fake.Now()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true, clock: fake})
	_, silent := holdTestHookLock(t, database)

	deadline := started.Add(testHookTimeout)
	answered := startTestHookCall(t, handler)
	awaitHookWaitingOnOthers(t, served, answered)
	awaitHookTimersAt(t, fake, answered, "the call's first poll of the held locks", started.Add(testHookPoll), 1)
	atDeadline := timersAt(fake.Armed(), deadline)
	fake.Set(deadline.Add(-time.Nanosecond))
	awaitHookTimersAt(t, fake, answered, "the call's poll at its timeout, armed once the poll a nanosecond before the timeout left it waiting", deadline, atDeadline+1)
	fake.Set(deadline)
	response := testwait.Receive(t, "the hook's answer once its timeout has run out", answered)
	if response.Code != http.StatusGatewayTimeout {
		t.Fatalf("disconnect hook with a silent process: status=%d body=%s, want 504", response.Code, response.Body.String())
	}
	body := decodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, response)
	if body.Code != "TEST_HOOK_TIMEOUT" || !strings.Contains(body.Error, strconv.Itoa(int(silent))) {
		t.Fatalf("timeout answer = %+v, want TEST_HOOK_TIMEOUT naming the silent process %d", body, silent)
	}
}

// A process that dies while a call waits for it takes its lock with its connection, and the call
// stops waiting for it: it answers once the processes still holding the lock have acknowledged,
// not at its timeout, which the server's clock, a fake, never reaches here. Until then it does not
// answer, since that process was alive when the call was sent. The call reads the held locks again
// on each poll (testHookPoll), on that clock, and arms its next poll only once a poll has returned
// and the call has gone round still owing an acknowledgement, so the test moves the fake to each
// poll in turn: the third poll armed shows the first two found the silent process's lock held and
// left the call waiting on it, with no answer, and nothing but a move of the fake or an
// acknowledgement the silent process never sends can end that wait. A call that passed over a live
// process answers at its own acknowledgement or at the first poll instead, which each wait fails
// on at once. The test then closes the silent process's connection, waits for its lock to go, and
// moves the fake to the third poll, which finds it gone. A call that never stopped waiting for the
// dead process waits for a timeout the fake never reaches, and the wait for its answer
// (testwait.Receive) fails the row by name.
func TestATestHookStopsWaitingForAProcessWhoseLockIsGone(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	started := fake.Now()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true, clock: fake})
	conn, silent := holdTestHookLock(t, database)

	answered := startTestHookCall(t, handler)
	awaitHookWaitingOnOthers(t, served, answered)
	poll := started.Add(testHookPoll)
	awaitHookTimersAt(t, fake, answered, "the call's first poll of the held locks", poll, 1)
	for range 2 {
		fake.Set(poll)
		poll = poll.Add(testHookPoll)
		awaitHookTimersAt(t, fake, answered, "the call's next poll, armed once the poll before it found the silent process's lock held", poll, 1)
	}
	requireHookUnanswered(t, answered, "while the silent process still held its lock")
	ctx := testwait.Context(t)
	if err := conn.Close(ctx); err != nil {
		t.Fatalf("close the silent process's connection: %v", err)
	}
	// The lock goes once the server has ended the closed connection's backend, which the third
	// poll must find gone.
	testwait.Until(t, "the silent process's lock to go with its connection", func() ([]int32, bool) {
		held, err := served.hooks.fanout.heldKeys(ctx, testHookLockNamespace)
		if err != nil {
			t.Fatalf("read the held test-hook locks: %v", err)
		}
		return held, !slices.Contains(held, silent)
	})
	fake.Set(poll)
	response := testwait.Receive(t, "the hook's answer once the silent process's lock went", answered)
	if response.Code != http.StatusOK {
		t.Fatalf("disconnect hook after the silent process died: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
}

// secondHookProcess is a second server process on database: a pool of its own (and so a listening
// connection and a lock of its own), its own document service and its own in-process conversation
// relay, as a second envoy-dispatch process holds. It answers that process's server once that
// process hears test hooks. register starts the process's listener and returns before it has
// dialed, and a call waits only for the processes holding a test-hook lock when it is sent
// (testHookFanout.call): a call sent sooner answers 200 without this process, which never hears
// it, so a viewer here waits for a frame that never comes. The process takes its lock only once
// it listens (testHookFanout.dial), so from then on every call reaches it and waits for its
// acknowledgement. The wait is the one the caller makes for its own lock (awaitOwnLock), on the
// shared wait's context (testwait.Context), whose one bound is the test binary's deadline: how
// long a loaded machine takes to connect is not under test. Its cleanups wait for the process's
// background work and its document service's shutdown through the shared wait too.
func secondHookProcess(t *testing.T, database *store.Store) *httptest.Server {
	t.Helper()
	second := storetest.SecondProcess(t, database)
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: second, Events: broker, Origins: testOrigins, Settle: 20 * time.Millisecond})
	t.Cleanup(func() { _ = docstest.Shutdown(t, context.Background(), documents) })
	deps, err := NewDeps(DepsInput{
		Store:       second,
		Identity:    headerIdentity(second),
		AgentTokens: sharedAgentTokens(t, "agent-token"),
		ServerURL:   "https://dispatch.example",
		Docs:        documents,
		Events:      broker,
		TestHooks:   TestHooks{Enabled: true},
		AgentStream: agentstream.NewMemory(),
	})
	if err != nil {
		t.Fatalf("second process's dependencies: %v", err)
	}
	mux := http.NewServeMux()
	served := register(mux, t.Context(), deps)
	t.Cleanup(func() { waitBackgroundOf(t, served) })
	if _, _, err := served.hooks.fanout.awaitOwnLock(testwait.Context(t), testHookLockNamespace); err != nil {
		t.Fatalf("the second process's test-hook listener did not take its lock: %v", err)
	}
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// A published frame travels to every process inside the hook's notification, and one
// notification carries less than Postgres's 8000-byte payload. A frame several times that - a
// replay of a long transcript, which the browser suite sets - reaches a viewer on the other
// process byte for byte, multi-byte characters included, whatever notification boundary they fall
// on.
func TestAFrameLargerThanOneNotificationReachesAViewerOnTheOtherProcessWhole(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true, agentStream: agentstream.NewMemory()})
	other := secondHookProcess(t, database)

	viewer := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(other.URL, "http")+"/ws/live", asUser("alice")).read()
	viewer.subscribeAgent(t, "agent", plannerSessionID)
	if data := viewer.agentFrame(t, "agent", "responder"); data == "" {
		t.Fatal("the viewer's first frame is not the responder verdict")
	}

	frame := map[string]any{"v": 1, "kind": "message", "text": strings.Repeat("ünïcødé ✓ the relay carries this turn. ", 700)}
	want, err := json.Marshal(frame)
	if err != nil {
		t.Fatalf("encode the frame: %v", err)
	}
	if len(want) < 3*8000 {
		t.Fatalf("the frame is %d bytes, want several notifications' worth", len(want))
	}
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+plannerSessionID+"/stream/_test/publish", frame, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("publish a %d-byte frame: status=%d body=%s", len(want), response.Code, response.Body.String())
	}
	if data := viewer.agentFrame(t, "agent", "frame"); data != string(want) {
		t.Fatalf("the other process's viewer read %d bytes, want the %d-byte frame whole", len(data), len(want))
	}
}

// A call's part count is read off the notification, which any connection to the database can
// send, so a process caps it at the most any call is split into before it allocates a slot per
// part. The cap still admits the largest call a request can make: a frame of maxJSONRequestBytes
// made wholly of a byte json.Marshal escapes widest, to a session id in its longest form.
func TestAHookNotificationNamingMorePartsThanAnyCallIsDropped(t *testing.T) {
	t.Parallel()
	encoded, err := json.Marshal(testHookCall{
		Hook: hookPublishFrame, Session: "urn:uuid:" + plannerSessionID, As: "replay",
		Frame: strings.Repeat("\x01", int(maxJSONRequestBytes)),
	})
	if err != nil {
		t.Fatalf("encode the largest call: %v", err)
	}
	largest := splitTestHookCall("largest", string(encoded))
	if len(largest) > testHookMaxParts {
		t.Fatalf("the largest call a request can make is split into %d parts, past the cap of %d", len(largest), testHookMaxParts)
	}
	fanout := &testHookFanout{partial: map[string]*testHookParts{}}
	fanout.heard(largest[0])
	if partial := fanout.partial["largest"]; partial == nil || len(partial.pieces) != len(largest) || partial.have != 1 {
		t.Fatalf("the largest call's first part was not kept for its %d parts: %#v", len(largest), partial)
	}

	fanout.heard("too-many 1 " + strconv.Itoa(testHookMaxParts+1) + " {")
	if partial, kept := fanout.partial["too-many"]; kept {
		t.Fatalf("a notification naming %d parts, one past the cap, was kept for %d parts", testHookMaxParts+1, len(partial.pieces))
	}
}

// resetPeer is a second process of this build on the database a reset test runs on, as
// secondResetProcess builds it: its server, its own store on that database, its document
// service, and the address it serves at.
type resetPeer struct {
	served    *server
	database  *store.Store
	documents *docs.Service
	url       string
}

// secondResetProcess is a second dispatchd-test process of this build on database, as
// secondHookProcess builds one: a pool of its own (and so a listening connection and locks of its
// own), its own document service, stamped with resetHookCommit, with the test hooks on and an
// empty registry of the components its reset resets, which a test fills. It answers once that
// process holds its test reset lock, so every reset sent from then on reaches it and waits for
// it (testHookFanout.callReset).
func secondResetProcess(t *testing.T, database *store.Store) *resetPeer {
	t.Helper()
	second := storetest.SecondProcess(t, database)
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: second, Events: broker, Origins: testOrigins, Settle: 20 * time.Millisecond})
	t.Cleanup(func() { _ = docstest.Shutdown(t, context.Background(), documents) })
	deps, err := NewDeps(DepsInput{
		Store:             second,
		Identity:          headerIdentity(second),
		AgentTokens:       sharedAgentTokens(t, "agent-token"),
		ServerURL:         testServerURL,
		Docs:              documents,
		Events:            broker,
		BuildCommit:       resetHookCommit,
		HorizonStallAfter: horizontest.StallWarning,
		HorizonWarnEvery:  horizontest.StallWarning,
		TestHooks:         TestHooks{Enabled: true, Resetters: &TestResetters{}},
	})
	if err != nil {
		t.Fatalf("second process's dependencies: %v", err)
	}
	mux := http.NewServeMux()
	served := register(mux, t.Context(), deps)
	t.Cleanup(func() { waitBackgroundOf(t, served) })
	if _, _, err := served.hooks.fanout.awaitOwnLock(testwait.Context(t), testHookResetLockNamespace); err != nil {
		t.Fatalf("the second process's test-hook listener did not take its reset lock: %v", err)
	}
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return &resetPeer{served: served, database: second, documents: documents, url: server.URL}
}

// dial opens a GET /ws/live socket to the peer and reads it.
func (p *resetPeer) dial(t *testing.T) *socketClient {
	t.Helper()
	return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(p.url, "http")+"/ws/live", withBearer("agent-token")).servedBy(p.database).read()
}

// resetHolds is every hold another process's reset left on served (hookHoldReaders), by reset.
func resetHolds(served *server) map[string]resetHold {
	fanout := served.hooks.fanout
	fanout.mu.Lock()
	defer fanout.mu.Unlock()
	holds := map[string]resetHold{}
	for reset, hold := range fanout.resets {
		holds[reset] = *hold
	}
	return holds
}

// requireOneResetHold fails t unless served holds exactly one reset's hold, with its block-index
// fence held and the test gate closed.
func requireOneResetHold(t *testing.T, served *server, while string) {
	t.Helper()
	holds := resetHolds(served)
	if len(holds) != 1 {
		t.Fatalf("%s the peer holds %d resets' holds, want one", while, len(holds))
	}
	for _, hold := range holds {
		if hold.fence == nil || !hold.gateClosed {
			t.Fatalf("%s the peer's hold holds the block-index fence %t and the closed gate %t, want both", while, hold.fence != nil, hold.gateClosed)
		}
	}
}

// countingResetter is a registered component that counts its ResetForTest calls, and fails
// each one with fail when it is set.
type countingResetter struct {
	mu    sync.Mutex
	calls int
	fail  error
}

func (c *countingResetter) ResetForTest(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	return c.fail
}

func (c *countingResetter) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

// A reset sent to one process of this build reaches the other: Phase 1 holds that process's
// block-index fence and closes its gate for the reset while the transaction runs (the hook is held
// in its transaction by a lock on issues the test holds), and resets nothing there yet; after the
// commit, its Phase 3 resets its registered components once, its relay (its reset epoch moves) and
// its event horizon (its generation advances), and leaves it holding nothing.
func TestResetHookFanoutAcrossTwoHeadProcesses(t *testing.T) {
	// Not parallel: the reset closes the process's one test gate (testgate.Close), which waits for
	// every gated pass inside it, so it may not run beside a parallel test that holds one open.
	rig := newResetRig(t, testServerOptions{})
	peer := secondResetProcess(t, rig.database)
	ctx := testwait.Context(t)
	here, there := &countingResetter{}, &countingResetter{}
	rig.served.deps.TestHooks.Resetters.Register("here", here)
	peer.served.deps.TestHooks.Resetters.Register("there", there)
	peerHorizon := peer.served.horizon()
	generation, epoch := peerHorizon.Generation(), peer.served.eventRelay.epoch()
	createPlainIssue(t, rig.handler, "FANO")

	blocker := holdTableLock(t, rig.database, "issues")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- sendReset(rig.handler) }()
	awaitResetWaitingFor(t, rig.database, answered, "issues")
	requireOneResetHold(t, peer.served, "while the reset's transaction waits,")
	if here.count() != 0 || there.count() != 0 {
		t.Fatalf("while the reset's transaction waits, the components were reset %d times here and %d there, want none", here.count(), there.count())
	}
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatalf("let go of issues: %v", err)
	}

	requireResetAnsweredOK(t, testwait.Receive(t, "the reset's answer", answered))
	if here.count() != 1 || there.count() != 1 {
		t.Errorf("the reset reset the components %d times here and %d there, want once each", here.count(), there.count())
	}
	if got := peerHorizon.Generation(); got <= generation {
		t.Errorf("the peer's event horizon stands at generation %d after the reset, want above %d", got, generation)
	}
	if got := peer.served.eventRelay.epoch(); got != epoch+1 {
		t.Errorf("the peer's relay stands at reset epoch %d after the reset, want %d", got, epoch+1)
	}
	if holds := resetHolds(peer.served); len(holds) != 0 {
		t.Errorf("after the reset the peer still holds %d resets' holds, want none", len(holds))
	}
}

// olderBuildProcess is a process of an older build on the database, as far as the test hooks go:
// it listens on testHooksChannel alone and holds the test-hook lock, keyed by its connection's
// backend pid, but no test reset lock, and acknowledges each call it hears as that build does:
// 200 for a hook it knows, and 500 TEST_HOOK_FAILED for one it does not (runTestHook). heard is
// every hook it was sent, in order.
type olderBuildProcess struct {
	mu    sync.Mutex
	hooks []string
}

func (p *olderBuildProcess) heard() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.hooks)
}

// startOlderBuildProcess starts an olderBuildProcess on database, listening and holding its lock
// before it answers; it stops at the test's end.
func startOlderBuildProcess(t *testing.T, database *store.Store) *olderBuildProcess {
	t.Helper()
	conn, err := pgx.ConnectConfig(t.Context(), database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("open the older build's listening connection: %v", err)
	}
	key := int32(conn.PgConn().PID())
	if _, err := conn.Exec(t.Context(), "listen "+testHooksChannel); err != nil {
		t.Fatalf("listen as the older build: %v", err)
	}
	if _, err := conn.Exec(t.Context(), `select pg_advisory_lock($1, $2)`, testHookLockNamespace, key); err != nil {
		t.Fatalf("take the older build's test-hook lock: %v", err)
	}
	older := &olderBuildProcess{}
	known := []string{hookDisconnectSockets, hookRotateSockets, hookQuiesceDocuments, hookPublishFrame}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		partial := map[string][]string{}
		for {
			notification, err := conn.WaitForNotification(ctx)
			if err != nil {
				return
			}
			id, part, parts, piece, ok := parseTestHookPart(notification.Payload)
			if !ok {
				continue
			}
			if partial[id] == nil {
				partial[id] = make([]string, parts)
			}
			partial[id][part-1] = piece
			if slices.Contains(partial[id], "") {
				continue
			}
			var call testHookCall
			_ = json.Unmarshal([]byte(strings.Join(partial[id], "")), &call)
			delete(partial, id)
			older.mu.Lock()
			older.hooks = append(older.hooks, call.Hook)
			older.mu.Unlock()
			ack := testHookAck{ID: id, Key: key, Status: http.StatusOK}
			if !slices.Contains(known, call.Hook) {
				ack.Status, ack.Body = testHookFailure(http.StatusInternalServerError, "TEST_HOOK_FAILED", "a process does not know the hook "+call.Hook)
			}
			payload, _ := json.Marshal(ack)
			_, _ = database.Pool.Exec(ctx, `select pg_notify($1, $2)`, testHookAcksChannel, string(payload))
		}
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the older build's listener to stop", done)
		_ = conn.Close(context.Background())
	})
	return older
}

// A process of an older build holds the test-hook lock and acts on the quiesce every reset sends
// to every process, but holds no test reset lock: the reset sends it none of its own messages,
// whose names that build does not know, and waits for it on none of them. The reset answers 200,
// and the older process heard the quiesce alone. A reset that sent its messages where every
// process hears them, or waited for every process holding the test-hook lock, answers the older
// build's 500 naming the message it does not know.
func TestResetHookFanoutSkipsPeerWithoutResetLock(t *testing.T) {
	// Not parallel: the reset closes the process's one test gate (testgate.Close), which waits for
	// every gated pass inside it, so it may not run beside a parallel test that holds one open.
	rig := newResetRig(t, testServerOptions{})
	older := startOlderBuildProcess(t, rig.database)

	requireResetAnsweredOK(t, postReset(t, rig.handler, nil))
	if heard := older.heard(); !slices.Equal(heard, []string{hookQuiesceDocuments}) {
		t.Fatalf("the older build's process heard %q, want the quiesce alone", heard)
	}
}
