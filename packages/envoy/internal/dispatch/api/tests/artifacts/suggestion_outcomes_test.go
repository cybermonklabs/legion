//go:build testhooks

package artifacts_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func postOutcomeMessage(t *testing.T, handler http.Handler, issueKey, actor, body string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/messages", map[string]any{
		"body": body,
	}, actor)
	if response.Code != http.StatusCreated {
		t.Fatalf("post a message on %s: status=%d body=%s", issueKey, response.Code, response.Body.String())
	}
}

func outcomeCursor(t *testing.T, database *store.Store) *int64 {
	t.Helper()
	var cursor *int64
	if err := database.Pool.QueryRow(context.Background(), `select event_id from suggestion_outcome_cursor`).Scan(&cursor); err != nil {
		t.Fatalf("read the suggestion outcome cursor: %v", err)
	}
	return cursor
}

func seedOutcomeSuggestion(t *testing.T, database *store.Store, source, target string, actor model.Actor) {
	t.Helper()
	var recorded time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		insert into write_suggestions
			(source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id, suggested_issue_key)
		values ('issue', $1, $3, $4, 'related', 0, 'issue', $2, $2)
		returning created_at
	`, source, target, actor.Kind, actor.ID).Scan(&recorded); err != nil {
		t.Fatalf("seed the issue suggestion: %v", err)
	}
	apitest.AwaitDatabasePast(t, database, recorded)
}

func sweepSuggestionOutcomes(t *testing.T, srv *api.ServerForTest) error {
	t.Helper()
	_, err := apiasks.SweepSuggestionOutcomePagesForTest(t.Context(), api.ServerDepsForTest(srv).Store.Pool, testserver.SafeHorizon(t, srv), apiasks.SuggestionOutcomePageForTest, 0)
	return err
}

type idleSweep struct {
	handler        http.Handler
	database       *store.Store
	server         *api.ServerForTest
	counter        *sweepStatements
	clock          *clocktest.Fake
	waits          *testwait.Stream[apitest.SweepWait]
	wakes          *pglisten.Hub
	target, source string
}

type sweepStatements struct {
	storetest.StatementCounter
	pages atomic.Int64

	mu            sync.Mutex
	reading, read int64
}

func (s *sweepStatements) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "from suggestion_outcome_cursor for update") {
		s.pages.Add(1)
	}
	if strings.Contains(data.SQL, "young as (") && len(data.Args) == 4 {
		if safe, ok := data.Args[3].(int64); ok {
			s.mu.Lock()
			s.reading = safe
			s.mu.Unlock()
		}
	}
	return s.StatementCounter.TraceQueryStart(ctx, conn, data)
}

func (s *sweepStatements) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if data.Err == nil && data.CommandTag.String() == "COMMIT" {
		s.mu.Lock()
		s.read = max(s.read, s.reading)
		s.mu.Unlock()
	}
	s.StatementCounter.TraceQueryEnd(ctx, conn, data)
}

func (s *sweepStatements) readThrough() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.read
}

// wakeForCommit wakes the sweep as the process's events.LogWaker does for a commit.
func (s idleSweep) wakeForCommit() { s.wakes.Signal(events.EventsChannel) }

func (s idleSweep) runWokenPass(t *testing.T, what string) apitest.SweepWait {
	t.Helper()
	return apitest.MoveToArmedPass(t, what, s.waits, s.clock, apiasks.SuggestionScheduleMinGapForTest(&apiasks.SuggestionOutcomeScheduleForTest), int(s.counter.pages.Load()))
}

func startIdleSweep(t *testing.T, project string, settle time.Duration) idleSweep {
	t.Helper()
	sweep := startOutcomeSweep(t, project, settle)
	sweep.runWokenPass(t, "the pass the hub's LISTEN earned").RequireRest(t, sweep.clock)
	return sweep
}

func startOutcomeSweep(t *testing.T, project string, settle time.Duration) idleSweep {
	t.Helper()
	fake := clocktest.New(apitest.FakeClockEpoch)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake})
	apitest.CreateSuggestionProject(t, handler, project)
	target := apitest.CreateOutcomeIssue(t, handler, project, "Target issue")
	source := apitest.CreateOutcomeIssue(t, handler, project, "Source issue")

	hub := &pglisten.Hub{Owner: "suggestion outcome test", Dial: database.Pool.Listener}
	wake := hub.Wake(events.EventsChannel)
	connected := make(chan struct{})
	hub.OnConnected(sync.OnceFunc(func() { close(connected) }))

	srv := testserver.DirectServer(deps)
	counter := &sweepStatements{}
	counted := storetest.Traced(t, database.Pool, counter, nil)
	schedule := apiasks.SuggestionOutcomeScheduleForTest
	(*apiasks.SuggestionScheduleClockForTest(&schedule)), (*apiasks.SuggestionScheduleSettleForTest(&schedule)) = api.ServerClockForTest(srv), settle
	waits := testserver.RecordSweepWaits(&schedule, func() int { return int(counter.pages.Load()) })
	sweep := idleSweep{
		handler: handler, database: database, server: srv, target: target, source: source,
		counter: counter, clock: fake, waits: waits, wakes: hub,
	}
	apitest.RunSweep(t, func(ctx context.Context) {
		apiasks.RunSuggestionOutcomeSweepForTest(ctx, counted, api.ServerHorizonForTest(srv), wake, schedule)
	})
	apitest.SweepWaitAfterPage(t, "the boot pass", waits, 1).RequireRest(t, fake)
	if outcomeCursor(t, database) == nil {
		t.Fatal("the boot pass did not set the cursor")
	}
	apitest.RunSweep(t, hub.Run)
	testwait.Receive(t, "the hub's connection", connected)
	return sweep
}

// If this test fails because it is brittle, delete it.
func TestTheSuggestionSweepMakesNoStatementWithNoEvents(t *testing.T) {
	t.Parallel()
	sweep := startOutcomeSweep(t, "OIDLE", 0)
	seedOutcomeSuggestion(t, sweep.database, sweep.source, sweep.target, model.Actor{Kind: "user", ID: "alice"})
	sweep.runWokenPass(t, "the pass the hub's LISTEN earned, after the seed").RequireRest(t, sweep.clock)
	counter := &storetest.StatementCounter{}
	counted := storetest.Traced(t, sweep.database.Pool, counter, nil)
	conn, err := counted.Acquire(t.Context())
	if err != nil {
		t.Fatalf("open the counted connection before the bubble: %v", err)
	}
	store.ReleaseAsNew(t.Context(), conn)
	before := int(counter.Count())
	testwait.Bubble(t, func(t testing.TB) {
		schedule := apiasks.SuggestionOutcomeScheduleForTest
		(*apiasks.SuggestionScheduleSettleForTest(&schedule)) = 0
		waits := testserver.RecordSweepWaits(&schedule, func() int { return int(counter.Count()) })
		atRest := func(w apitest.SweepWait) bool { return !w.Armed }
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		wake, ended := make(chan struct{}, 1), make(chan struct{})
		go func() {
			defer close(ended)
			apiasks.RunSuggestionOutcomeSweepForTest(ctx, counted, events.NewHorizon(sweep.database.Pool), wake, schedule)
		}()
		booted := testwait.Next(t, "the boot pass to end in a rest", waits, atRest).Count
		wake <- struct{}{}
		woken := testwait.Next(t, "the woken pass to end in a rest", waits, atRest).Count
		if booted == before || woken == booted {
			t.Fatalf("the sweep made %d statements at its boot and %d on a wake, want both passes counted", booted-before, woken-booted)
		}
		testwait.Idle(t, time.Hour, "the hour holds sixty of the sweep's minimum gaps, so a timer or a goroutine beside the loop that swept with no wake shows its statements")
		if made := int(counter.Count()) - woken; made != 0 {
			t.Errorf("the sweep pool with no events: %d statements in an hour, want none", made)
		}
		stop()
		synctest.Wait()
		select {
		case <-ended:
		default:
			t.Error("the sweep still runs once its context ended")
		}
	})
	if row := readSuggestionOutcome(t, sweep.server, sweep.source, sweep.target); row.Outcome != "ignored" {
		t.Fatalf("outcome = %+v with no event written; want ignored", row)
	}
}

func TestAnEventByTheActorOnTheSuggestedIssueWakesTheSweepAndMarksActedOn(t *testing.T) {
	t.Parallel()
	settle := (*apiasks.SuggestionScheduleSettleForTest(&apiasks.SuggestionOutcomeScheduleForTest))
	sweep := startIdleSweep(t, "OWAKE", settle)
	seedOutcomeSuggestion(t, sweep.database, sweep.source, sweep.target, model.Actor{Kind: "user", ID: "alice"})

	postOutcomeMessage(t, sweep.handler, sweep.target, "alice", "Adding the new detail here instead.")
	ageSuggestionLog(t, sweep.database, 2*settle)
	testserver.SafeHorizon(t, sweep.server)
	sweep.wakeForCommit()
	sweep.runWokenPass(t, "the pass the target message woke").RequireRest(t, sweep.clock)
	if row := readSuggestionOutcome(t, sweep.server, sweep.source, sweep.target); row.Outcome != "acted_on" || row.Detail != "the suggested issue was updated directly" {
		t.Fatalf("outcome = %+v; want acted_on with the direct-update detail", row)
	}
}

func TestWritesMomentsApartAreJudgedTogetherAsActedOn(t *testing.T) {
	t.Parallel()
	const settle = apitest.PastTheRun
	sweep := startIdleSweep(t, "OTOGETHER", settle)
	seedOutcomeSuggestion(t, sweep.database, sweep.source, sweep.target, model.Actor{Kind: "user", ID: "alice"})

	postOutcomeMessage(t, sweep.handler, sweep.source, "alice", "Looking into this here first.")
	comment := newestEventID(t, sweep.database, sweep.source, "comment.created")
	testserver.SafeHorizon(t, sweep.server)
	sweep.wakeForCommit()
	wait := sweep.runWokenPass(t, "the pass the source comment woke")
	if through := sweep.counter.readThrough(); through < comment {
		t.Fatalf("the sweep committed a page through %d; want at least %d, the source comment's id", through, comment)
	}
	if earliest := sweep.clock.Now().Add(apiasks.SuggestionScheduleMinGapForTest(&apiasks.SuggestionOutcomeScheduleForTest)); !wait.Armed || !wait.At.After(earliest) || wait.At.After(sweep.clock.Now().Add(settle)) {
		t.Fatalf("the young pass next waits at %+v; want a settle timer after %v and within %v of the fake's moment", wait, earliest, settle)
	}
	if row := readSuggestionOutcome(t, sweep.server, sweep.source, sweep.target); row.Outcome != "ignored" {
		t.Fatalf("outcome = %+v once a page had read the comment; want it held back for its settle, not judged alone", row)
	}
	postOutcomeMessage(t, sweep.handler, sweep.target, "alice", "Adding the new detail here instead.")

	ageSuggestionLog(t, sweep.database, 2*settle)
	testserver.SafeHorizon(t, sweep.server)
	sweep.wakeForCommit()
	sweep.runWokenPass(t, "the pass the target update woke").RequireRest(t, sweep.clock)
	if row := readSuggestionOutcome(t, sweep.server, sweep.source, sweep.target); row.Outcome != "acted_on" {
		t.Fatalf("outcome = %+v; want acted_on, the update written moments after the comment", row)
	}
}

func newestEventID(t *testing.T, database *store.Store, issueKey, eventType string) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(), `
		select id from events where issue_key = $1 and type = $2 order by id desc limit 1
	`, issueKey, eventType).Scan(&id); err != nil {
		t.Fatalf("read the newest %s event of %s: %v", eventType, issueKey, err)
	}
	return id
}

func ageSuggestionLog(t *testing.T, database *store.Store, by time.Duration) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		with aged as (
			update events set created_at = created_at - $1::float8 * interval '1 second' returning 1
		)
		update write_suggestions set created_at = created_at - $1::float8 * interval '1 second'
	`, by.Seconds()); err != nil {
		t.Fatalf("age the event log and the suggestions by %s: %v", by, err)
	}
}

func TestAYoungSuggestionIsNotJudgedByAnOlderEventOfItsIssues(t *testing.T) {
	t.Parallel()
	const settle = 2 * time.Second
	ctx := context.Background()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	srv := testserver.DirectServer(deps)
	apitest.CreateSuggestionProject(t, handler, "OYOUNG")
	target := apitest.CreateOutcomeIssue(t, handler, "OYOUNG", "Target issue")
	source := apitest.CreateOutcomeIssue(t, handler, "OYOUNG", "Source issue")
	if err := sweepSuggestionOutcomes(t, srv); err != nil {
		t.Fatalf("first sweep: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from write_suggestions where source_issue_key = $1`, source); err != nil {
		t.Fatalf("clear the suggestions filing recorded: %v", err)
	}

	postOutcomeMessage(t, handler, target, "bob", "A note of my own on the target.")
	older := apitest.LastEventID(t, database)
	ageSuggestionLog(t, database, settle)
	pass, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the young pass's transaction: %v", err)
	}
	defer func() { _ = pass.Rollback(context.Background()) }()
	seedOutcomeSuggestion(t, database, source, target, model.Actor{Kind: "user", ID: "alice"})
	postOutcomeMessage(t, handler, source, "alice", "Looking into this here first.")

	safe := testserver.SafeHorizon(t, srv)
	if _, _, err := asks.JudgeSuggestions(ctx, pass, safe, apiasks.SuggestionOutcomePageForTest, settle); err != nil {
		t.Fatalf("judge a page while the suggestion is young: %v", err)
	}
	if err := pass.Commit(ctx); err != nil {
		t.Fatalf("commit the young pass: %v", err)
	}
	switch cursor := outcomeCursor(t, database); {
	case cursor == nil:
		t.Fatalf("the cursor is unset after the young pass; want it at event %d, bob's message", older)
	case *cursor != older:
		t.Fatalf("cursor = %d after the young pass; want %d: the page carries bob's message, settle old, and stops at alice's younger comment", *cursor, older)
	}
	if row := readSuggestionOutcome(t, srv, source, target); row.Outcome != "ignored" {
		t.Fatalf("outcome = %+v while the suggestion is younger than settle; want ignored until it is settle old", row)
	}

	postOutcomeMessage(t, handler, target, "alice", "Adding the new detail here instead.")
	ageSuggestionLog(t, database, settle)
	if _, err := apiasks.SweepSuggestionOutcomePagesForTest(ctx, database.Pool, testserver.SafeHorizon(t, srv), apiasks.SuggestionOutcomePageForTest, settle); err != nil {
		t.Fatalf("sweep once the suggestion is settle old: %v", err)
	}
	if row := readSuggestionOutcome(t, srv, source, target); row.Outcome != "acted_on" {
		t.Fatalf("outcome = %+v; want acted_on, the update written moments after the comment", row)
	}
}

func TestASuggestionCommittedAfterALaterStartedEventIsStillJudged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	srv := testserver.DirectServer(deps)
	apitest.CreateSuggestionProject(t, handler, "ORACE")
	target := apitest.CreateOutcomeIssue(t, handler, "ORACE", "Target issue")
	source := apitest.CreateOutcomeIssue(t, handler, "ORACE", "Source issue")
	if err := sweepSuggestionOutcomes(t, srv); err != nil {
		t.Fatalf("first sweep: %v", err)
	}

	recording, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the suggestion's transaction: %v", err)
	}
	defer func() { _ = recording.Rollback(context.Background()) }()
	var began time.Time
	if err := recording.QueryRow(ctx, `select now()`).Scan(&began); err != nil {
		t.Fatalf("read the suggestion's transaction's start: %v", err)
	}
	apitest.AwaitDatabasePast(t, database, began)
	postOutcomeMessage(t, handler, target, "alice", "Adding the new detail here instead.")

	if err := sweepSuggestionOutcomes(t, srv); err != nil {
		t.Fatalf("sweep before the suggestion commits: %v", err)
	}
	if cursor, last := outcomeCursor(t, database), apitest.LastEventID(t, database); cursor == nil || *cursor != last {
		t.Fatalf("cursor = %v after the pass that read the event; want the last event id %d", cursor, last)
	}
	if _, err := recording.Exec(ctx, `
		insert into write_suggestions
			(source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id, suggested_issue_key)
		values ('issue', $1, 'user', 'alice', 'related', 0, 'issue', $2, $2)
	`, source, target); err != nil {
		t.Fatalf("record the suggestion: %v", err)
	}
	if err := recording.Commit(ctx); err != nil {
		t.Fatalf("commit the suggestion: %v", err)
	}

	if err := sweepSuggestionOutcomes(t, srv); err != nil {
		t.Fatalf("sweep after the suggestion commits: %v", err)
	}
	if row := readSuggestionOutcome(t, srv, source, target); row.Outcome != "acted_on" {
		t.Fatalf("outcome = %+v; want acted_on, from the event the earlier pass had already read", row)
	}
}

// If this test fails because it is brittle, delete it.
func TestAFullPageJudgesTheWritesMadeWithinItsSettle(t *testing.T) {
	t.Parallel()
	const settle = time.Minute
	for name, later := range map[string]struct {
		by   time.Duration
		want string
	}{
		"moments later":     {settle / 2, "acted_on"},
		"a settle and more": {2 * settle, "overridden"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := poolguard.WithTransactionTracking(t.Context())
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
			srv := testserver.DirectServer(deps)
			apitest.CreateSuggestionProject(t, handler, "OPAIR")
			target := apitest.CreateOutcomeIssue(t, handler, "OPAIR", "Target issue")
			source := apitest.CreateOutcomeIssue(t, handler, "OPAIR", "Source issue")
			seedOutcomeSuggestion(t, database, source, target, model.Actor{Kind: "user", ID: "alice"})
			if err := sweepSuggestionOutcomes(t, srv); err != nil {
				t.Fatalf("first sweep: %v", err)
			}
			postOutcomeMessage(t, handler, source, "alice", "Looking into this here first.")
			onSource := apitest.LastEventID(t, database)
			postOutcomeMessage(t, handler, target, "alice", "Adding the new detail here instead.")
			onTarget := apitest.LastEventID(t, database)
			appendUnrelatedEvents(t, database, deps, target, 1)
			if _, err := database.Pool.Exec(ctx, `
				with log as (
					update events set created_at = now() - interval '1 hour'
						+ case when id > $2 then $4::float8 when id > $1 then $3::float8 else 0 end * interval '1 second'
				)
				update write_suggestions set created_at = now() - interval '2 hours'
			`, onSource, onTarget, later.by.Seconds(), (10 * settle).Seconds()); err != nil {
				t.Fatalf("set the two writes %s apart, and another write later: %v", later.by, err)
			}

			if _, err := apiasks.SweepSuggestionOutcomePagesForTest(ctx, database.Pool, testserver.SafeHorizon(t, srv), 1, settle); err != nil {
				t.Fatalf("sweep a page of one event at a time: %v", err)
			}
			if row := readSuggestionOutcome(t, srv, source, target); row.Outcome != later.want {
				t.Fatalf("outcome = %+v with the target's update %s after the source's comment; want %s", row, later.by, later.want)
			}
		})
	}
}

func appendUnrelatedEvents(t *testing.T, database *store.Store, deps core.Deps, issue string, count int) {
	t.Helper()
	ctx := poolguard.WithTransactionTracking(t.Context())
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the unrelated event writes: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	for range count {
		event := core.OwnerEventForTest(core.IssueOwnerForTest(issue), "message.created", model.Actor{Kind: "user", ID: "bob"}, model.MessageEventPayload{Message: model.Message{Body: "Unrelated progress."}})
		if _, err := deps.Events.Append(ctx, tx, event); err != nil {
			t.Fatalf("append an unrelated event: %v", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the unrelated events: %v", err)
	}
}

func TestASweepReadsEveryPageOfABacklog(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(t.Context())
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	srv := testserver.DirectServer(deps)
	apitest.CreateSuggestionProject(t, handler, "OPAGE")
	target := apitest.CreateOutcomeIssue(t, handler, "OPAGE", "Target issue")
	source := apitest.CreateOutcomeIssue(t, handler, "OPAGE", "Source issue")
	noise := apitest.CreateOutcomeIssue(t, handler, "OPAGE", "Unrelated issue")
	seedOutcomeSuggestion(t, database, source, target, model.Actor{Kind: "user", ID: "alice"})
	if err := sweepSuggestionOutcomes(t, srv); err != nil {
		t.Fatalf("first sweep: %v", err)
	}
	appendUnrelatedEvents(t, database, deps, noise, 4)
	postOutcomeMessage(t, handler, target, "alice", "Adding the new detail here instead.")

	const page = 2
	safe := testserver.SafeHorizon(t, srv)
	full, _, err := apiasks.JudgeSuggestionPageInTransactionForTest(ctx, database.Pool, safe, page, 0)
	if err != nil {
		t.Fatalf("one page: %v", err)
	}
	if !full {
		t.Fatal("a page of two out of five new events reported itself short")
	}
	if row := readSuggestionOutcome(t, srv, source, target); row.Outcome != "ignored" {
		t.Fatalf("outcome = %+v after the first page; want ignored, its event two pages on", row)
	}
	if _, err := apiasks.SweepSuggestionOutcomePagesForTest(ctx, database.Pool, safe, page, 0); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if row := readSuggestionOutcome(t, srv, source, target); row.Outcome != "acted_on" {
		t.Fatalf("outcome = %+v after the sweep; want acted_on", row)
	}
	if cursor, last := outcomeCursor(t, database), apitest.LastEventID(t, database); cursor == nil || *cursor != last {
		t.Fatalf("cursor = %v after the sweep; want the last event id %d", cursor, last)
	}
}

type touchedPassCost struct {
	statements       int64
	suggestionRows   int64
	eventRows        int64
	sequentialReads  int64
	resolvedAsWanted bool
}

const oldSuggestions = 1000

func touchedPassFixture(t *testing.T) func(pending bool) touchedPassCost {
	t.Helper()
	const project = "OCOST"
	ctx := context.Background()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	srv := testserver.DirectServer(deps)
	apitest.CreateSuggestionProject(t, handler, project)
	target := apitest.CreateOutcomeIssue(t, handler, project, "Target issue")
	source := apitest.CreateOutcomeIssue(t, handler, project, "Source issue")
	quietIssue := apitest.CreateOutcomeIssue(t, handler, project, "Quiet issue")
	quietDocument := testserver.CreateProjectDocument(t, handler, project, "Quiet notes", "# Quiet notes\n")
	activeDocument := testserver.CreateProjectDocument(t, handler, project, "Active notes", "# Active notes\n")
	asked := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+quietDocument.ID+"/asks", map[string]any{
		"question": "Which quiet option do we keep?",
	}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("open an ask on the quiet document: status=%d body=%s", asked.Code, asked.Body.String())
	}
	quietAsk := apitest.DecodeBody[apitest.TestAskWithSuggestions](t, asked).ID
	if _, err := database.Pool.Exec(ctx, `
		insert into write_suggestions
			(source_kind, source_issue_key, source_artifact_id, source_ask_id, actor_kind, actor_id, role, rank,
			 suggested_kind, suggested_id, suggested_issue_key, outcome)
		select 'issue', $1::text, null, null, 'user', 'alice', 'related', 0, 'issue', $1::text || '-' || n, $1::text, 'ignored'
		  from generate_series(1, $4::int / 2) n
		union all
		select 'ask', null, $2::uuid, $3::uuid, 'user', 'alice', 'related', 0, 'issue', $1::text || '-' || n, $1::text, 'ignored'
		  from generate_series(1, $4::int / 2) n
	`, quietIssue, quietDocument.ID, quietAsk, oldSuggestions); err != nil {
		t.Fatalf("seed old suggestions: %v", err)
	}
	if err := sweepSuggestionOutcomes(t, srv); err != nil {
		t.Fatalf("first sweep: %v", err)
	}
	var stillPending int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from write_suggestions
		 where (source_issue_key = $1 or source_artifact_id = $2) and suggested_id like $1 || '-%' and outcome = 'ignored'
	`, quietIssue, quietDocument.ID).Scan(&stillPending); err != nil {
		t.Fatalf("count old pending suggestions: %v", err)
	}
	if stillPending != oldSuggestions {
		t.Fatalf("%d old suggestions are pending after the first sweep; want %d", stillPending, oldSuggestions)
	}
	seedOutcomeSuggestion(t, database, source, target, model.Actor{Kind: "user", ID: "alice"})
	postOutcomeMessage(t, handler, target, "alice", "Adding the new detail here instead.")
	commented := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+activeDocument.ID+"/comments", map[string]any{
		"body": "Progress on the active notes.",
	}, "bob")
	if commented.Code != http.StatusCreated {
		t.Fatalf("comment on the active document: status=%d body=%s", commented.Code, commented.Body.String())
	}

	safe := testserver.SafeHorizon(t, srv)
	return func(pending bool) touchedPassCost {
		t.Helper()
		outcome := "overridden"
		if pending {
			outcome = "ignored"
		}
		changed, err := database.Pool.Exec(ctx, `
			update write_suggestions set outcome = $3
			 where swept and (source_issue_key = $1 or source_artifact_id = $2) and suggested_id like $1 || '-%'
		`, quietIssue, quietDocument.ID, outcome)
		if err != nil {
			t.Fatalf("set old suggestions to %s: %v", outcome, err)
		}
		if changed.RowsAffected() != oldSuggestions {
			t.Fatalf("set %d swept suggestions to %s; want %d", changed.RowsAffected(), outcome, oldSuggestions)
		}
		if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `vacuum analyze write_suggestions`); err != nil {
			t.Fatalf("vacuum write_suggestions: %v", err)
		}
		return measureTouchedPass(t, database.Pool, safe, source, target)
	}
}

func measureTouchedPass(t *testing.T, pool *store.Pool, safe int64, source, target string) touchedPassCost {
	t.Helper()
	ctx := t.Context()
	counter := &storetest.StatementCounter{}
	counted := storetest.Traced(t, pool, counter, map[string]string{"enable_seqscan": "off", "jit": "off"})
	tx, err := counted.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the page's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	before := counter.Count()
	if _, _, err := asks.JudgeSuggestions(ctx, tx, safe, apiasks.SuggestionOutcomePageForTest, 0); err != nil {
		t.Fatalf("judge the page: %v", err)
	}
	cost := touchedPassCost{statements: counter.Count() - before}
	rows, err := tx.Query(ctx, `
		select relname, seq_tup_read, coalesce(idx_tup_fetch, 0)
		  from pg_stat_xact_user_tables
		 where relname in ('write_suggestions', 'events')`)
	if err != nil {
		t.Fatalf("read the page's table statistics: %v", err)
	}
	for rows.Next() {
		var table string
		var sequential, fetched int64
		if err := rows.Scan(&table, &sequential, &fetched); err != nil {
			t.Fatalf("scan the page's table statistics: %v", err)
		}
		cost.sequentialReads += sequential
		switch table {
		case "write_suggestions":
			cost.suggestionRows = sequential + fetched
		case "events":
			cost.eventRows = sequential + fetched
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the page's table statistics: %v", err)
	}
	var outcome string
	if err := tx.QueryRow(ctx, `select outcome from write_suggestions where source_issue_key = $1 and suggested_id = $2`, source, target).Scan(&outcome); err != nil {
		t.Fatalf("read the new suggestion's outcome: %v", err)
	}
	cost.resolvedAsWanted = outcome == "acted_on"
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("restore the cursor and suggestion for the other measurement: %v", err)
	}
	return cost
}

// If this test fails because it is brittle, delete it.
func TestOldPendingSuggestionsOnOtherIssuesCostAPassNothing(t *testing.T) {
	t.Parallel()
	measure := touchedPassFixture(t)
	without, with := measure(false), measure(true)
	t.Logf("none pending: %+v; 1,000 pending: %+v", without, with)
	if !without.resolvedAsWanted || !with.resolvedAsWanted {
		t.Fatalf("the page did not mark the new suggestion acted_on (without old pending: %v, with: %v)", without.resolvedAsWanted, with.resolvedAsWanted)
	}
	if with.statements != without.statements {
		t.Errorf("the page made %d statements with 1,000 old pending suggestions and %d without", with.statements, without.statements)
	}
	if with.suggestionRows != without.suggestionRows {
		t.Errorf("the page read %d write_suggestions rows with 1,000 old pending suggestions and %d without", with.suggestionRows, without.suggestionRows)
	}
	if with.eventRows != without.eventRows {
		t.Errorf("the page read %d events rows with 1,000 old pending suggestions and %d without", with.eventRows, without.eventRows)
	}
	if with.sequentialReads != 0 || without.sequentialReads != 0 {
		t.Errorf("the page read %d rows sequentially with 1,000 old pending suggestions and %d without; want none", with.sequentialReads, without.sequentialReads)
	}
}

func suggestionOutcomeAt(t *testing.T, srv *api.ServerForTest, sourceIssueKey, suggestedID string) *time.Time {
	t.Helper()
	var at *time.Time
	if err := api.ServerDepsForTest(srv).Store.Pool.QueryRow(context.Background(), `
		select outcome_at from write_suggestions where source_issue_key = $1 and suggested_id = $2
	`, sourceIssueKey, suggestedID).Scan(&at); err != nil {
		t.Fatalf("read when the suggestion was judged: %v", err)
	}
	return at
}

func TestTheSuggestionSweepTrailsTheSafeHorizon(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	srv := testserver.DirectServer(deps)
	apitest.CreateSuggestionProject(t, handler, "OHORIZON")
	target := apitest.CreateOutcomeIssue(t, handler, "OHORIZON", "Target issue")
	source := apitest.CreateOutcomeIssue(t, handler, "OHORIZON", "Source issue")
	other := apitest.CreateOutcomeIssue(t, handler, "OHORIZON", "Other issue")
	if err := sweepSuggestionOutcomes(t, srv); err != nil {
		t.Fatalf("first sweep: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from write_suggestions where source_issue_key = $1`, source); err != nil {
		t.Fatalf("clear the suggestions filing recorded: %v", err)
	}
	seedOutcomeSuggestion(t, database, source, target, model.Actor{Kind: "session", ID: "seed"})

	fake := clocktest.New(apitest.FakeClockEpoch)
	schedule := testserver.SweepRunnerSchedule
	(*apiasks.SuggestionScheduleClockForTest(&schedule)) = fake
	low, _, commitLow := apitest.AppendOutOfOrder(t, database, deps.Events, target, other)
	next, err := apiasks.SuggestionOutcomePassForTest(ctx, database.Pool, api.ServerHorizonForTest(srv), schedule)
	if err != nil {
		t.Fatalf("the pass run while the lower id is still open: %v", err)
	}
	switch cursor := outcomeCursor(t, database); {
	case cursor == nil:
		t.Fatalf("the cursor is unset after a pass run while event %d could still commit", low)
	case *cursor >= low:
		t.Fatalf("cursor = %d after a pass run while event %d could still commit; want it below that id", *cursor, low)
	}
	if row := readSuggestionOutcome(t, srv, source, target); row.Outcome != "ignored" {
		t.Fatalf("outcome = %+v while the event that resolves the suggestion could still commit; want ignored", row)
	}
	if want := fake.Now().Add(apiasks.SuggestionScheduleMinGapForTest(&schedule)); !next.Equal(want) {
		t.Fatalf("the pass held above the horizon asked to run again at %v; want %v, one gap after the fake's moment", next, want)
	}

	commitLow()
	if safe := testserver.SafeHorizon(t, srv); safe < low {
		t.Fatalf("the safe horizon is %d once event %d has committed; want it at or above that id", safe, low)
	}
	if _, err := apiasks.SuggestionOutcomePassForTest(ctx, database.Pool, api.ServerHorizonForTest(srv), schedule); err != nil {
		t.Fatalf("the pass run once the lower id has committed: %v", err)
	}
	if row := readSuggestionOutcome(t, srv, source, target); row.Outcome != "acted_on" || row.Detail != "the suggested issue was updated directly" {
		t.Fatalf("outcome = %+v once the event that resolves the suggestion has committed; want acted_on by the direct update", row)
	}
	switch cursor := outcomeCursor(t, database); {
	case cursor == nil:
		t.Fatalf("the cursor is unset after the pass that read event %d", low)
	case *cursor < low:
		t.Fatalf("cursor = %d after the pass that read event %d; want it at or above that id", *cursor, low)
	}
	judged := suggestionOutcomeAt(t, srv, source, target)
	if _, err := apiasks.SuggestionOutcomePassForTest(ctx, database.Pool, api.ServerHorizonForTest(srv), schedule); err != nil {
		t.Fatalf("the pass after the suggestion was judged: %v", err)
	}
	if again := suggestionOutcomeAt(t, srv, source, target); judged == nil || again == nil || !again.Equal(*judged) {
		t.Fatalf("the suggestion was judged at %v and again at %v; want one judgement", judged, again)
	}
}

func TestTheFirstPassOfAJustStartedProcessStartsAtTheNewestEvent(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	srv := testserver.DirectServer(deps)
	apitest.CreateSuggestionProject(t, handler, "OSTART")
	target := apitest.CreateOutcomeIssue(t, handler, "OSTART", "Target issue")
	postOutcomeMessage(t, handler, target, "alice", "A message on the target issue")
	if cursor := outcomeCursor(t, database); cursor != nil {
		t.Fatalf("cursor = %d before any pass has run; want it null", *cursor)
	}

	newest := apitest.LastEventID(t, database)
	schedule := apiasks.SuggestionOutcomeScheduleForTest
	if _, err := apiasks.SuggestionOutcomePassForTest(t.Context(), database.Pool, api.ServerHorizonForTest(srv), schedule); err != nil {
		t.Fatalf("the first pass of a just-started process: %v", err)
	}
	switch cursor := outcomeCursor(t, database); {
	case cursor == nil:
		t.Fatalf("the cursor is unset after the first pass; want it at event %d, the newest there is", newest)
	case *cursor != newest:
		t.Fatalf("cursor = %d after the first pass of a just-started process; want %d, the newest event id, so the passes after it read the log from there rather than from the start",
			*cursor, newest)
	}
}

// If this test fails because it is brittle, delete it.
func TestACrowdedIssueCostsAPassOnlyItsNewEvents(t *testing.T) {
	t.Parallel()
	const project, history, open = "OCROWD", 400, 200
	ctx := t.Context()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	srv := testserver.DirectServer(deps)
	apitest.CreateSuggestionProject(t, handler, project)
	target := apitest.CreateOutcomeIssue(t, handler, project, "Target issue")
	crowded := apitest.CreateOutcomeIssue(t, handler, project, "Crowded issue")
	if _, err := database.Pool.Exec(ctx, `
		insert into write_suggestions
			(source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id, suggested_issue_key)
		select 'issue', $1::text, 'user', 'carol', 'related', 0, 'issue', $1::text || '-' || n, $1::text
		  from generate_series(1, $2::int) n
	`, crowded, open); err != nil {
		t.Fatalf("seed the crowded issue's open suggestions: %v", err)
	}
	appendUnrelatedEvents(t, database, deps, crowded, history)
	if err := sweepSuggestionOutcomes(t, srv); err != nil {
		t.Fatalf("first sweep: %v", err)
	}
	seedOutcomeSuggestion(t, database, crowded, target, model.Actor{Kind: "user", ID: "alice"})
	postOutcomeMessage(t, handler, crowded, "bob", "One more note here.")
	postOutcomeMessage(t, handler, target, "alice", "Adding the new detail here instead.")
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `vacuum analyze events, write_suggestions`); err != nil {
		t.Fatalf("vacuum the tables: %v", err)
	}

	cost := measureTouchedPass(t, database.Pool, testserver.SafeHorizon(t, srv), crowded, target)
	t.Logf("a pass over new events of an issue with %d older ones and %d open suggestions: %+v", history, open, cost)
	if !cost.resolvedAsWanted {
		t.Fatal("the page did not mark the new suggestion acted_on")
	}
	if cost.suggestionRows < open {
		t.Fatalf("the page read %d write_suggestions rows, want the %d open ones it has to judge", cost.suggestionRows, open)
	}
	if cost.eventRows >= history {
		t.Errorf("the page read %d events rows, want fewer than one read of the %d that earlier passes judged", cost.eventRows, history)
	}
	if cost.sequentialReads != 0 {
		t.Errorf("the page read %d rows sequentially; want none", cost.sequentialReads)
	}
}
