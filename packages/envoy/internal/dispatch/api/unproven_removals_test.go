package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// namingSession is a subscriber or follower DELETE's body whose actor names session, with origin
// as its actor's origin where it is not nil.
func namingSession(session string, origin map[string]any) map[string]any {
	actor := map[string]any{"kind": "session", "id": session}
	if origin != nil {
		actor["origin"] = origin
	}
	return map[string]any{"actor": actor}
}

// tmuxPaneOrigin is an actor's origin that names a tmux pane, as the agents' client writes it when
// its session runs in one (envoy-client's dispatch-cwd.ts).
var tmuxPaneOrigin = map[string]any{"machine": "box-a", "cwd": "/work", "tmux": "legion:3.1", "pane": "%12"}

// countEventsOfType is how many events of type typ database holds.
func countEventsOfType(t *testing.T, database *store.Store, typ string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where type = $1`, typ).Scan(&count); err != nil {
		t.Fatalf("count the %s events: %v", typ, err)
	}
	return count
}

// unprovenRemovalTimes is each kind's time of the last subscriber DELETE by a credential that
// names a session but proves none, as unproven_session_removals holds it.
func unprovenRemovalTimes(t *testing.T, database *store.Store) map[string]time.Time {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select kind, last_at from unproven_session_removals`)
	if err != nil {
		t.Fatalf("read unproven_session_removals: %v", err)
	}
	times := map[string]time.Time{}
	var kind string
	var at time.Time
	if _, err := pgx.ForEachRow(rows, []any{&kind, &at}, func() error {
		times[kind] = at
		return nil
	}); err != nil {
		t.Fatalf("read unproven_session_removals: %v", err)
	}
	return times
}

// recordingSince is the record's start row of unproven_session_removals_since, with now() of the statement
// that read it, so every age the tests take of it is on the database's clock.
type recordingSince struct {
	StartedAt, SpanStartedAt, HeartbeatAt, Now time.Time
}

// readRecordingSince answers the record's start row, or nil where the table holds none.
func readRecordingSince(t *testing.T, database *store.Store) *recordingSince {
	t.Helper()
	var since recordingSince
	err := database.Pool.QueryRow(t.Context(), `
		select started_at, span_started_at, heartbeat_at, now() from unproven_session_removals_since`).
		Scan(&since.StartedAt, &since.SpanStartedAt, &since.HeartbeatAt, &since.Now)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatalf("read unproven_session_removals_since: %v", err)
	}
	return &since
}

// servingLatch is one server's latch of the native removal step as a process runs it: the start
// time's insert once the process serves (RecordStartTime), Start where latchOptions.start says, then
// Run on a fake clock with serving closed, whose ticks the test makes by moving that clock to the
// latch's wait.
type servingLatch struct {
	latch *Latch
	fake  *clocktest.Fake
	stop  func()
}

// latchOptions is how a test's server runs its latch: its setting, whether its
// DISPATCH_INBOX_PREFIX is set, the logger its failures go to, the hooks of its turn-on write, the
// fake clock it waits on, where the test shares one between two latches (nil: a clock of its own),
// the time its facts and heartbeat take in place of the database's now() (Latch.factsAt; nil:
// now()), its read of catch-up's served key (nil: a process with no NATS), and whether it starts as
// a process does, Start before Run, where a restart's row needs Start's read of the record and its
// repair.
type latchOptions struct {
	setting, inboxPrefixSet bool
	logger                  *slog.Logger
	hooks                   turnOnHooks
	fake                    *clocktest.Fake
	at                      *time.Time
	served                  ServedReader
	start                   bool
}

// startServingLatch starts a server's latch on database with the setting at setting, logging to
// logger, and stops it at the test's end at the latest.
func startServingLatch(t *testing.T, database *store.Store, setting bool, logger *slog.Logger) *servingLatch {
	t.Helper()
	return startLatchWith(t, database, latchOptions{setting: setting, logger: logger})
}

// startLatchWith is startServingLatch with every option of the latch the test's.
func startLatchWith(t *testing.T, database *store.Store, options latchOptions) *servingLatch {
	t.Helper()
	if err := RecordStartTime(t.Context(), database.Pool); err != nil {
		t.Fatalf("record the start time: %v", err)
	}
	fake := options.fake
	if fake == nil {
		fake = clocktest.New(time.Date(2026, time.December, 21, 9, 0, 0, 0, time.UTC))
	}
	latch := NewLatch(database.Pool, options.setting, options.inboxPrefixSet, turnOnRecordCommit, fake, options.served)
	latch.logger = options.logger
	latch.hooks = options.hooks
	latch.factsAt = options.at
	if options.start {
		if _, err := latch.Start(t.Context()); err != nil {
			t.Fatalf("start the latch: %v", err)
		}
	}
	serving := make(chan struct{})
	close(serving)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		latch.Run(ctx, serving)
	}()
	stop := sync.OnceFunc(func() {
		cancel()
		<-stopped
	})
	testcleanup.Add(t, stop)
	return &servingLatch{latch: latch, fake: fake, stop: stop}
}

// tick moves the latch's clock to its wait's deadline, so its minute tick runs once, and returns
// once the latch has armed its next wait, which it does when the tick is done.
func (s *servingLatch) tick(t *testing.T) {
	t.Helper()
	moveToTicks(t, s.fake, 1).awaitDone(t)
}

// latchMove is one move of a fake clock that n latches wait on: the deadline of the earliest wait
// it fired, and how many waits the clock had armed before it.
type latchMove struct {
	fake     *clocktest.Fake
	n        int
	earliest time.Time
	arms     int
}

// moveToTicks moves fake, the clock n latches wait on, by the rule for a clock move: once each
// latch has armed a wait more than 54 s and at most 60 s past the fake's moment when the test began
// to wait (Run's wait), it sets the fake to the latest of those deadlines, so every latch's tick
// comes in the one move. A hooked tick's steps come between this move and awaitDone.
func moveToTicks(t *testing.T, fake *clocktest.Fake, n int) latchMove {
	t.Helper()
	from := fake.Now()
	armed := fake.AwaitArmedWhere(t, "each latch's wait for its next tick", func(armed []time.Time) bool {
		if len(armed) != n {
			return false
		}
		for _, deadline := range armed {
			if deadline.Sub(from) <= 54*time.Second || deadline.Sub(from) > time.Minute {
				return false
			}
		}
		return true
	})
	move := latchMove{fake: fake, n: n, earliest: armed[0], arms: fake.Arms()}
	fake.Set(armed[len(armed)-1])
	return move
}

// awaitDone returns once each latch the move fired has armed its next wait, which Run arms only once
// its tick's body has returned: more than 54 s past the earliest deadline the move fired, since a
// latch woken there may read the fake at it, and at most 60 s past the fake's new moment.
func (m latchMove) awaitDone(t *testing.T) {
	t.Helper()
	now := m.fake.Now()
	m.fake.AwaitArmedWhere(t, "each latch's next wait, armed once its tick is done", func(armed []time.Time) bool {
		if len(armed) != m.n || m.fake.Arms() < m.arms+m.n {
			return false
		}
		for _, deadline := range armed {
			if deadline.Sub(m.earliest) <= 54*time.Second || deadline.Sub(now) > time.Minute {
				return false
			}
		}
		return true
	})
}

// unprovenRemovalsMember is the unproven_session_removals member of the latch's /healthz object.
func unprovenRemovalsMember(t *testing.T, latch *Latch) map[string]any {
	t.Helper()
	object := healthzObject(t, latch.Healthz(RecordRead{Read: true}))
	member, ok := object["unproven_session_removals"].(map[string]any)
	if !ok {
		t.Fatalf("native_removal = %v, want an unproven_session_removals object", object)
	}
	return member
}

// requireMemberTime requires value, a member of the /healthz object, to be the RFC 3339 time want,
// or null where want is nil.
func requireMemberTime(t *testing.T, what string, value any, want *time.Time) {
	t.Helper()
	if want == nil {
		if value != nil {
			t.Fatalf("%s = %v, want null", what, value)
		}
		return
	}
	text, ok := value.(string)
	if !ok {
		t.Fatalf("%s = %v, want the time %s", what, value, want.Format(time.RFC3339Nano))
	}
	got, err := time.Parse(time.RFC3339Nano, text)
	if err != nil || !got.Equal(*want) {
		t.Fatalf("%s = %q, want the time %s", what, text, want.Format(time.RFC3339Nano))
	}
}

// subscriberRemovalRoutes is every subscriber DELETE the route table mounts, each DELETE whose
// pattern ends in /subscribers/{session_id}, at each version that serves it.
func subscriberRemovalRoutes(t *testing.T) []apiRoute {
	t.Helper()
	var removals []apiRoute
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		if route.Method == http.MethodDelete && strings.HasSuffix(route.Pattern, "/subscribers/{session_id}") {
			removals = append(removals, route)
		}
	}
	if len(removals) < 4 {
		t.Fatalf("the route table mounts %d subscriber DELETEs, want at least the four of an issue and a project document on both versions", len(removals))
	}
	return removals
}

// A credential that proves no session and holds no person scope cannot remove a session's
// subscription where the native removal step is on, on every subscriber DELETE the route table
// mounts, so a new one that skips the rule fails here: a personal token without the person scope
// whose body names the path's session is refused 403 OAUTH_SCOPE_REQUIRED, with no
// subscription.remove_requested committed and no listener call, while the session's own
// broker-issued token and a personal token holding the person scope remove it. With the step off
// the same personal token removes it, as at main.
func TestEverySubscriberRemovalRouteRefusesAnUnprovenSessionWhereTheStepIsOn(t *testing.T) {
	t.Parallel()
	routes := subscriberRemovalRoutes(t)
	for _, stepOn := range []bool{true, false} {
		database := storetest.Open(t)
		if stepOn {
			writeTurnOnRecord(t, database)
		}
		envoyURL, listener := newFakeListener(t, nil, nil)
		rig := newBrokerTokenRigOn(t, testServerOptions{envoyURL: envoyURL, store: database, nativeRemoval: &fakeRemoval{}})
		fixture := seedProject(t, rig, brokerTestProject, "Unproven removals")
		read := rig.asPerson(t, http.MethodGet, "/api/v1/artifacts/"+fixture.document, nil)
		if read.Code != http.StatusOK {
			t.Fatalf("read the project document %s: status=%d body=%s", fixture.document, read.Code, read.Body.String())
		}
		document := decodeBody[model.Artifact](t, read)
		follow := func() {
			listener.mu.Lock()
			listener.interests[brokerTestSession] = []string{
				issueSubscriberBase(fixture.issue) + ".>", documentSubscriberBase(document.Project, document.Slug) + ".>",
			}
			listener.mu.Unlock()
		}
		unproven := personalTokenHolding(t, database)
		person := personalTokenHolding(t, database, model.ScopePerson)
		caller := newBrokerCaller(t)
		const brokerToken = "a-session-token"
		rig.broker.Says(brokerToken, liveNamedToken(caller.jkt))

		for _, route := range routes {
			path := strings.NewReplacer("{key}", fixture.issue, "{id}", fixture.document, "{session_id}", brokerTestSession).Replace(route.Pattern)
			follow()
			requested := countEventsOfType(t, database, "subscription.remove_requested")
			calls := len(listener.unsubscribeCalls())
			byUnproven := agentRequest(t, rig.handler, http.MethodDelete, path, namingSession(brokerTestSession, nil), unproven)
			if !stepOn {
				if byUnproven.Code != http.StatusNoContent {
					t.Fatalf("step off: DELETE %s by a personal token without the person scope naming the path's session: status=%d body=%s, want 204 as at main",
						path, byUnproven.Code, byUnproven.Body.String())
				}
				continue
			}
			if byUnproven.Code != http.StatusForbidden || responseCode(t, byUnproven) != apicode.OAuthScopeRequired.Name() {
				t.Fatalf("step on: DELETE %s by a personal token without the person scope naming the path's session: status=%d body=%s, want 403 OAUTH_SCOPE_REQUIRED",
					path, byUnproven.Code, byUnproven.Body.String())
			}
			if got := countEventsOfType(t, database, "subscription.remove_requested"); got != requested {
				t.Fatalf("step on: the refused DELETE %s committed %d subscription.remove_requested, want none", path, got-requested)
			}
			if got := len(listener.unsubscribeCalls()); got != calls {
				t.Fatalf("step on: the refused DELETE %s asked the listener for %d removals, want none", path, got-calls)
			}

			follow()
			bySession := rig.serve(caller.presenting(t, http.MethodDelete, path, brokerToken, nil))
			if bySession.Code == http.StatusForbidden || bySession.Code != http.StatusNoContent {
				t.Fatalf("step on: DELETE %s by the session's own broker-issued token: status=%d body=%s, want it not refused",
					path, bySession.Code, bySession.Body.String())
			}
			follow()
			byPerson := agentRequest(t, rig.handler, http.MethodDelete, path, namingSession(brokerTestSession, nil), person)
			if byPerson.Code == http.StatusForbidden || byPerson.Code != http.StatusNoContent {
				t.Fatalf("step on: DELETE %s by a personal token holding the person scope: status=%d body=%s, want it not refused",
					path, byPerson.Code, byPerson.Body.String())
			}
		}
	}
}

// A personal token holding the person scope removes a session's subscription as its person, also
// where its body's actor names the path's session, where the native removal step is on: the route
// asks for the person scope before it takes the path's session as the caller's own, so both
// subscription.remove_requested and subscription.removed record the person, with the session as
// the agent it acted beside, and never the session. With the step off the route keeps main's
// order, which takes the path's session first and records the removal as that session.
func TestAPersonScopedRemovalOfANamedSessionRecordsAskerPerson(t *testing.T) {
	t.Parallel()
	for _, stepOn := range []bool{true, false} {
		database := storetest.Open(t)
		if stepOn {
			writeTurnOnRecord(t, database)
		}
		frame := newLatchFrameWith(t, database, database, NewLatch(database.Pool, false, false, "", clock.Real(), nil), &fakeRemoval{})
		person := personalTokenHolding(t, database, model.ScopePerson)

		for _, version := range []string{"v1", "v2"} {
			frame.listener.mu.Lock()
			frame.listener.interests[frame.session] = []string{issueSubscriberBase(frame.key) + ".>"}
			frame.listener.mu.Unlock()
			path := "/api/" + version + "/issues/" + frame.key + "/subscribers/" + frame.session
			removed := agentRequest(t, frame.handler, http.MethodDelete, path, namingSession(frame.session, nil), person)
			if removed.Code != http.StatusNoContent {
				t.Fatalf("step on %t: DELETE %s by a person-scoped token naming the path's session: status=%d body=%s, want 204",
					stepOn, path, removed.Code, removed.Body.String())
			}
		}
		rows, err := database.Pool.Query(t.Context(), `
			select type, payload -> 'by' from events
			where type in ('subscription.remove_requested', 'subscription.removed') order by id`)
		if err != nil {
			t.Fatalf("read the removal events: %v", err)
		}
		var typ string
		var recorded []byte
		read := 0
		if _, err := pgx.ForEachRow(rows, []any{&typ, &recorded}, func() error {
			read++
			var by model.Actor
			if err := json.Unmarshal(recorded, &by); err != nil {
				return err
			}
			asPerson := by.Kind == "user" && by.ID == "alice" && by.Act != nil && by.Act.Session == frame.session
			asSession := by.Kind == "session" && by.ID == frame.session
			if stepOn && !asPerson {
				t.Errorf("step on: %s records by %+v, want the person alice acting beside session %s", typ, by, frame.session)
			}
			if !stepOn && !asSession {
				t.Errorf("step off: %s records by %+v, want session %s as at main", typ, by, frame.session)
			}
			return nil
		}); err != nil {
			t.Fatalf("read the removal events: %v", err)
		}
		if read != 4 {
			t.Fatalf("step on %t: the store holds %d removal events, want a request and a completion for each of the two DELETEs", stepOn, read)
		}
	}
}

// Each kind of credential that names a session but proves none raises its own time of the last
// such subscriber DELETE, at the database's clock and never lower: the shared agent token whose
// actor's origin names no tmux pane (transition), the same token whose origin names one (tmux),
// and a personal token without the person scope (other). A later DELETE raises the time, one that
// comes before the time stored leaves it, and the other kinds' times stay. A second server on the
// same database reports each time on /healthz once its minute tick has read them. Where the time
// cannot be stored, as for a database user without insert and update on the record, the DELETE
// answers 503 ENVOY_UNAVAILABLE saying nothing was recorded, and does nothing more: no
// subscription.remove_requested, no listener call, and the follow stays.
func TestAnUnprovenSessionRemovalRecordsItsKindsTimeAndTheTimeSurvivesARestart(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	frame := newLatchFrame(t, database, database)
	unproven := personalTokenHolding(t, database)
	for _, kind := range []struct {
		name, token string
		origin      map[string]any
		version     string
	}{
		{"transition", "agent-token", nil, "v1"},
		{"tmux", "agent-token", tmuxPaneOrigin, "v2"},
		{"other", unproven, nil, "v1"},
	} {
		remove := func() {
			t.Helper()
			frame.listener.mu.Lock()
			frame.listener.interests[frame.session] = []string{issueSubscriberBase(frame.key) + ".>"}
			frame.listener.mu.Unlock()
			path := "/api/" + kind.version + "/issues/" + frame.key + "/subscribers/" + frame.session
			response := agentRequest(t, frame.handler, http.MethodDelete, path, namingSession(frame.session, kind.origin), kind.token)
			if response.Code != http.StatusNoContent {
				t.Fatalf("%s: DELETE %s: status=%d body=%s, want 204 as at main", kind.name, path, response.Code, response.Body.String())
			}
		}
		others := unprovenRemovalTimes(t, database)
		delete(others, kind.name)

		before := databaseNow(t, database.Pool)
		remove()
		after := databaseNow(t, database.Pool)
		times := unprovenRemovalTimes(t, database)
		first, ok := times[kind.name]
		if !ok || first.Before(before) || first.After(after) {
			t.Fatalf("%s: after the DELETE the record holds %v, want the kind's time between %s and %s by the database's clock",
				kind.name, times, before.Format(time.RFC3339Nano), after.Format(time.RFC3339Nano))
		}
		for other, at := range others {
			if !times[other].Equal(at) {
				t.Fatalf("%s: the DELETE moved kind %s from %s to %s", kind.name, other, at.Format(time.RFC3339Nano), times[other].Format(time.RFC3339Nano))
			}
		}

		remove()
		if raised := unprovenRemovalTimes(t, database)[kind.name]; !raised.After(first) {
			t.Fatalf("%s: a later DELETE left the time at %s, want it raised past %s", kind.name, raised.Format(time.RFC3339Nano), first.Format(time.RFC3339Nano))
		}
		var ahead time.Time
		if err := database.Pool.QueryRow(t.Context(), `
			update unproven_session_removals set last_at = now() + interval '1 hour' where kind = $1 returning last_at`, kind.name).Scan(&ahead); err != nil {
			t.Fatalf("%s: move the kind's time an hour ahead: %v", kind.name, err)
		}
		remove()
		if kept := unprovenRemovalTimes(t, database)[kind.name]; !kept.Equal(ahead) {
			t.Fatalf("%s: a DELETE before the time stored moved it from %s to %s, want it kept", kind.name, ahead.Format(time.RFC3339Nano), kept.Format(time.RFC3339Nano))
		}
	}

	stored := unprovenRemovalTimes(t, database)
	second := startServingLatch(t, database, false, nil)
	second.tick(t)
	member := unprovenRemovalsMember(t, second.latch)
	kinds, ok := member["kinds"].(map[string]any)
	if member["state"] != "read" || !ok || len(kinds) != 3 {
		t.Fatalf("the second server's unproven_session_removals = %v, want state read and the three kinds", member)
	}
	for _, kind := range []string{"transition", "tmux", "other"} {
		at := stored[kind]
		requireMemberTime(t, "the second server's kinds."+kind, kinds[kind], &at)
	}

	t.Run("time_write_fails", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		frame := newLatchFrame(t, database, storeOfRoleWithout(t, database, "insert, update on unproven_session_removals"))
		path := "/api/v1/issues/" + frame.key + "/subscribers/" + frame.session
		response := agentRequest(t, frame.handler, http.MethodDelete, path, namingSession(frame.session, nil), "agent-token")
		body := response.Body.String()
		if response.Code != http.StatusServiceUnavailable || responseCode(t, response) != apicode.EnvoyUnavailable.Name() ||
			!strings.Contains(body, "nothing was recorded") || !strings.Contains(body, "ask again") {
			t.Fatalf("DELETE %s whose time cannot be stored: status=%d body=%s, want 503 ENVOY_UNAVAILABLE saying nothing was recorded and to ask again",
				path, response.Code, body)
		}
		if requested := countEventsOfType(t, database, "subscription.remove_requested"); requested != 0 {
			t.Fatalf("the store holds %d subscription.remove_requested, want none", requested)
		}
		if calls := frame.listener.unsubscribeCalls(); len(calls) != 0 {
			t.Fatalf("listener unsubscribe calls = %#v, want none", calls)
		}
		frame.listener.mu.Lock()
		followed := slices.Clone(frame.listener.interests[frame.session])
		frame.listener.mu.Unlock()
		if !slices.Contains(followed, issueSubscriberBase(frame.key)+".>") {
			t.Fatalf("the session's follow is %v after the refused DELETE, want it kept", followed)
		}
	})
}

// The record's start time is written once, at the first start of a server that keeps the record, and its
// span restarts only after a gap of more than 10 minutes in the minute heartbeats, every age on the
// database's clock. A restart and a second server within 10 minutes keep both. A gap of 11 minutes,
// and one of 2 hours, with no server running, moves the span's start to the next heartbeat's own
// time and keeps the start time. A server that serves 30 minutes, its heartbeats never more than 8
// minutes apart, and then restarts keeps its span.
func TestTheRecordsStartTimeIsWrittenOnceAndItsSpanRestartsAfterAGap(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	first := startServingLatch(t, database, false, nil)
	written := readRecordingSince(t, database)
	if written == nil || !written.StartedAt.Equal(written.SpanStartedAt) || written.StartedAt.After(written.Now) {
		t.Fatalf("after the first server's start R7's row is %+v, want its start time and span start written at its start", written)
	}
	first.tick(t)
	first.stop()
	startServingLatch(t, database, false, nil).tick(t)
	startServingLatch(t, database, true, nil).tick(t)
	if kept := readRecordingSince(t, database); !kept.StartedAt.Equal(written.StartedAt) || !kept.SpanStartedAt.Equal(written.SpanStartedAt) {
		t.Fatalf("after a restart and a second server R7's row is %+v, want the start time and span start %+v kept", kept, written)
	}

	for _, gap := range []string{"11 minutes", "2 hours"} {
		if _, err := database.Pool.Exec(t.Context(),
			`update unproven_session_removals_since set heartbeat_at = now() - $1::interval`, gap); err != nil {
			t.Fatalf("leave a gap of %s in the heartbeats: %v", gap, err)
		}
		next := startServingLatch(t, database, false, nil)
		next.tick(t)
		next.stop()
		after := readRecordingSince(t, database)
		if !after.StartedAt.Equal(written.StartedAt) || !after.SpanStartedAt.Equal(after.HeartbeatAt) || !after.SpanStartedAt.After(written.SpanStartedAt) {
			t.Fatalf("after a gap of %s the next heartbeat left R7's row %+v, want its span started at that heartbeat and its start time %s kept",
				gap, after, written.StartedAt.Format(time.RFC3339Nano))
		}
	}

	serving := startServingLatch(t, database, false, nil)
	serving.tick(t)
	spanStart := readRecordingSince(t, database).SpanStartedAt
	for range 4 {
		var moved time.Time
		if err := database.Pool.QueryRow(t.Context(), `
			update unproven_session_removals_since
			set heartbeat_at = heartbeat_at - interval '8 minutes', span_started_at = span_started_at - interval '8 minutes'
			returning span_started_at`).Scan(&moved); err != nil {
			t.Fatalf("move R7's heartbeat and span start 8 minutes back: %v", err)
		}
		spanStart = moved
		serving.tick(t)
	}
	serving.stop()
	startServingLatch(t, database, false, nil).tick(t)
	if after := readRecordingSince(t, database); !after.SpanStartedAt.Equal(spanStart) || after.Now.Sub(after.SpanStartedAt) < 30*time.Minute {
		t.Fatalf("after 30 minutes served and a restart R7's row is %+v, want the span started at %s kept",
			after, spanStart.Format(time.RFC3339Nano))
	}
}

// The ask and comment-thread follower DELETEs keep main's answer and leave no time in the record,
// at either value of the native removal step: the shared token naming a session removes it from
// an ask's and a thread's followers and is refused another session's, and a personal token without
// the person scope naming a session removes it, and the record holds no kind's time.
func TestAFollowerRemovalLeavesNoTimeInTheRecord(t *testing.T) {
	t.Parallel()
	for _, stepOn := range []bool{false, true} {
		f := newAnswersFixture(t)
		if stepOn {
			writeTurnOnRecord(t, f.database)
		}
		unproven := personalTokenHolding(t, f.database)
		askID := openAskAs(t, f.handler, f.issue, "s1", "Ship it?")
		replyToAskAs(t, f.handler, f.issue, askID, "s2", "Hold.")
		root := f.comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
		f.comment(t, map[string]any{"body": "Friday.", "reply_to": root}, answersSession)
		f.comment(t, map[string]any{"body": "Monday.", "reply_to": root}, answersOther)

		for _, removal := range []struct {
			path, token, named string
			status             int
			code               string
		}{
			{"/api/v1/asks/" + askID + "/followers/s2", "agent-token", "s1", http.StatusForbidden, "FOLLOWER_FORBIDDEN"},
			{"/api/v1/asks/" + askID + "/followers/s1", "agent-token", "s1", http.StatusNoContent, ""},
			{"/api/v2/asks/" + askID + "/followers/s2", unproven, "s2", http.StatusNoContent, ""},
			{"/api/v1/comments/" + root + "/followers/" + answersSession, "agent-token", answersOther, http.StatusForbidden, "FOLLOWER_FORBIDDEN"},
			{"/api/v1/comments/" + root + "/followers/" + answersSession, "agent-token", answersSession, http.StatusNoContent, ""},
			{"/api/v1/comments/" + root + "/followers/" + answersOther, unproven, answersOther, http.StatusNoContent, ""},
		} {
			response := agentRequest(t, f.handler, http.MethodDelete, removal.path, namingSession(removal.named, nil), removal.token)
			if response.Code != removal.status || (removal.code != "" && responseCode(t, response) != removal.code) {
				t.Fatalf("step on %t: DELETE %s naming %s: status=%d body=%s, want %d %s as at main",
					stepOn, removal.path, removal.named, response.Code, response.Body.String(), removal.status, removal.code)
			}
		}
		if times := unprovenRemovalTimes(t, f.database); len(times) != 0 {
			t.Fatalf("step on %t: after the follower DELETEs R7's record holds %v, want no time", stepOn, times)
		}
	}
}

// A tick whose heartbeat waits on a lock of the record's start row ends that wait at its statement
// bound: with a transaction of the test's own holding the row it has updated, the latch's tick
// logs the heartbeat's failure at the bound's deadline and goes on to arm its next wait.
func TestALatchTickWhoseHeartbeatWaitsEndsAtItsBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	logged, logger := serverLog()
	serving := startServingLatch(t, database, false, logger)
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds the start row: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), `update unproven_session_removals_since set heartbeat_at = heartbeat_at`); err != nil {
		t.Fatalf("hold the start row: %v", err)
	}
	serving.tick(t)
	if !strings.Contains(logged.String(), "write the heartbeat of the record of unproven session removals") ||
		!strings.Contains(logged.String(), "context deadline exceeded") {
		t.Fatalf("the tick logged no heartbeat that failed at its bound's deadline:\n%s", logged.String())
	}
}

// After the end-to-end reset empties the start row, the record reads as one with no start time, as
// before a first start: a server whose setting is on, whose DISPATCH_INBOX_PREFIX is set and that
// holds no turn-on record, with every other fact of the turn-on held, runs its minute tick after the
// row is deleted. Its /healthz object then reports the member read, with no start time and no span
// start, and lists the start time and the span pending with no time; the latch logs no error, the
// tick's heartbeat writes no row, and no turn-on record is written.
func TestAnEmptiedStartTimeRowReadsAsNoStartTime(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	logged, logger := serverLog()
	serving := startLatchWith(t, database, latchOptions{setting: true, inboxPrefixSet: true, logger: logger})
	serving.tick(t)
	if member := unprovenRemovalsMember(t, serving.latch); member["state"] != "read" || member["started_at"] == nil {
		t.Fatalf("before the delete unproven_session_removals = %v, want state read with its start time", member)
	}

	if _, err := database.Pool.Exec(t.Context(), `delete from unproven_session_removals_since`); err != nil {
		t.Fatalf("empty R7's row as the e2e reset does: %v", err)
	}
	serving.tick(t)
	member := unprovenRemovalsMember(t, serving.latch)
	if member["state"] != "read" {
		t.Fatalf("after the delete unproven_session_removals = %v, want state read", member)
	}
	requireMemberTime(t, "started_at", member["started_at"], nil)
	requireMemberTime(t, "span_started_at", member["span_started_at"], nil)
	requireHealthz(t, "after the delete", turnOnHealthz(t, serving.latch, database), false,
		TurnOnFact{Fact: turnOnFactStartTime}, TurnOnFact{Fact: turnOnFactSpan})
	requireTurnOnRecord(t, database, false, "after the delete")
	for _, level := range []string{"level=ERROR", "level=WARN"} {
		if strings.Contains(logged.String(), level) {
			t.Fatalf("the latch logged a failure reading the emptied row:\n%s", logged.String())
		}
	}
	if since := readRecordingSince(t, database); since != nil {
		t.Fatalf("after the tick R7's table holds %+v, want no row", *since)
	}
}
