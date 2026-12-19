package api

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// createOutcomeIssue files an issue in project as alice and returns its key.
func createOutcomeIssue(t *testing.T, handler http.Handler, project, title string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "force": true,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return decodeBody[testIssueWithSuggestions](t, response).Key
}

// postOutcomeMessage posts a message on issueKey as actor, which appends a message.created event
// on that issue.
func postOutcomeMessage(t *testing.T, handler http.Handler, issueKey, actor, body string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/messages", map[string]any{
		"body": body,
	}, actor)
	if response.Code != http.StatusCreated {
		t.Fatalf("post a message on %s: status=%d body=%s", issueKey, response.Code, response.Body.String())
	}
}

// outcomeCursor reads the sweep's cursor, nil while no pass has set it.
func outcomeCursor(t *testing.T, database *store.Store) *int64 {
	t.Helper()
	var cursor *int64
	if err := database.Pool.QueryRow(context.Background(), `select event_id from suggestion_outcome_cursor`).Scan(&cursor); err != nil {
		t.Fatalf("read the suggestion outcome cursor: %v", err)
	}
	return cursor
}

// lastEventID is the highest event id the database holds.
func lastEventID(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&id); err != nil {
		t.Fatalf("read the last event id: %v", err)
	}
	return id
}

// seedOutcomeSuggestion records actor's issue suggestion and ensures the next event can
// postdate it on the database's clock.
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
	awaitDatabasePast(t, database, recorded)
}

// sweepSuggestionOutcomes judges everything there is to judge at the server's page size, holding
// nothing back to settle, up to a safe horizon proven after the call (safeHorizon), so the pass
// reads every event committed before it: what a test that has just written what it wants judged
// needs.
func sweepSuggestionOutcomes(t *testing.T, srv *server) error {
	t.Helper()
	_, err := sweepSuggestionOutcomePages(t.Context(), srv.deps.Store.Pool, safeHorizon(t, srv), suggestionOutcomePage, 0)
	return err
}

// idleSweep is a sweep running as the server runs it - its woken loop on a real pglisten.Hub's
// wake on EventsChannel - at the server's gap on a fake clock, with the settle it is given.
// startIdleSweep returns once the boot pass and the pass the hub's LISTEN earned have returned
// and the loop reports that it is at rest.
type idleSweep struct {
	handler        http.Handler
	database       *store.Store
	server         *server
	counter        *sweepStatements
	clock          *clocktest.Fake
	waits          *testwait.Stream[sweepWait]
	target, source string
}

// sweepStatements counts the statements the idle sweep makes on its pool and, apart, the pages it
// begins: every page first reads the outcome cursor for update (judgeSuggestionPage), so every pass
// begins one page or more. It also keeps the highest safe horizon a committed page read events up
// to (readSuggestionPage's last argument): a page's own transaction
// (judgeSuggestionPageInTransaction) is the only one the sweep commits on that pool, and its pages
// run one at a time.
type sweepStatements struct {
	storetest.StatementCounter
	pages atomic.Int64

	mu sync.Mutex
	// reading is the safe horizon of the page read last begun; read the highest of a page committed.
	reading, read int64
}

func (s *sweepStatements) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "from suggestion_outcome_cursor for update") {
		s.pages.Add(1)
	}
	if data.SQL == readSuggestionPage && len(data.Args) == 4 {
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

// readThrough is the highest event id a page of the sweep has read up to and committed.
func (s *sweepStatements) readThrough() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.read
}

// runWokenPass runs a pass at the end of the current gap and returns its next wait report.
// Each pass of this fixture has only one page.
func (s idleSweep) runWokenPass(t *testing.T, what string) sweepWait {
	t.Helper()
	return moveToArmedPass(t, what, s.waits, s.clock, suggestionOutcomeSchedule.minGap, int(s.counter.pages.Load()))
}

func startIdleSweep(t *testing.T, project string, settle time.Duration) idleSweep {
	t.Helper()
	sweep := startOutcomeSweep(t, project, settle)
	sweep.runWokenPass(t, "the pass the hub's LISTEN earned").requireRest(t, sweep.clock)
	return sweep
}

// startOutcomeSweep leaves the hub's initial wake for the caller to serve on the fake clock.
func startOutcomeSweep(t *testing.T, project string, settle time.Duration) idleSweep {
	t.Helper()
	fake := clocktest.New(fakeClockEpoch)
	handler, database, deps := newTestServer(t, testServerOptions{clock: fake})
	createSuggestionProject(t, handler, project)
	target := createOutcomeIssue(t, handler, project, "Target issue")
	source := createOutcomeIssue(t, handler, project, "Source issue")

	hub := &pglisten.Hub{Owner: "suggestion outcome test", Dial: database.Pool.Listener}
	wake := hub.Wake(EventsChannel)
	connected := make(chan struct{})
	hub.OnConnected(sync.OnceFunc(func() { close(connected) }))

	srv := directServer(deps)
	counter := &sweepStatements{}
	counted := storetest.Traced(t, database.Pool, counter, nil)
	schedule := suggestionOutcomeSchedule
	schedule.clock, schedule.settle = srv.clock(), settle
	waits := recordSweepWaits(&schedule, func() int { return int(counter.pages.Load()) })
	sweep := idleSweep{
		handler: handler, database: database, server: srv, target: target, source: source,
		counter: counter, clock: fake, waits: waits,
	}
	// The sweep reads through the counted pool and observes the horizon through the server's own
	// (store.Pool.Horizon), so the counter sees the sweep's own statements alone.
	runSweep(t, func(ctx context.Context) { runSuggestionOutcomeSweep(ctx, counted, srv.horizon(), wake, schedule) })
	// Finish the boot pass before starting the hub so its initial wake earns its own pass.
	sweepWaitAfterPage(t, "the boot pass", waits, 1).requireRest(t, fake)
	if outcomeCursor(t, database) == nil {
		t.Fatal("the boot pass did not set the cursor")
	}
	runSweep(t, hub.Run)
	testwait.Receive(t, "the hub's connection", connected)
	return sweep
}

// After the hub's initial wake, no event calls for another pass. The loop reports rest,
// makes no statements, and leaves the suggestion ignored.
func TestTheSuggestionSweepMakesNoStatementWithNoEvents(t *testing.T) {
	t.Parallel()
	// The pass the hub's LISTEN earned runs after the seed, so it sees the suggestion. Settle 0
	// lets it judge on that pass, so it has no reason to ask for a later one.
	sweep := startOutcomeSweep(t, "OIDLE", 0)
	seedOutcomeSuggestion(t, sweep.database, sweep.source, sweep.target, model.Actor{Kind: "user", ID: "alice"})
	sweep.runWokenPass(t, "the pass the hub's LISTEN earned, after the seed").requireRest(t, sweep.clock)
	storetest.RequireNoStatementsBecause(t, &sweep.counter.StatementCounter, 3*time.Second,
		"the sweep pool with no events", "the loop's rest report covers its own work only; "+
			"it cannot establish that a separate goroutine using the counted pool makes no statements")
	if row := readSuggestionOutcome(t, sweep.server, sweep.source, sweep.target); row.Outcome != "ignored" {
		t.Fatalf("outcome = %+v with no event written; want ignored", row)
	}
}

// An event the suggestion's actor writes on the suggested issue wakes the idle sweep through its
// notification on a real pglisten.Hub. Age the rows on the database's clock, prove the horizon
// through the event, then move the fake to the pass the wake earned.
func TestAnEventByTheActorOnTheSuggestedIssueWakesTheSweepAndMarksActedOn(t *testing.T) {
	t.Parallel()
	settle := suggestionOutcomeSchedule.settle
	sweep := startIdleSweep(t, "OWAKE", settle)
	seedOutcomeSuggestion(t, sweep.database, sweep.source, sweep.target, model.Actor{Kind: "user", ID: "alice"})

	postOutcomeMessage(t, sweep.handler, sweep.target, "alice", "Adding the new detail here instead.")
	ageSuggestionLog(t, sweep.database, 2*settle)
	safeHorizon(t, sweep.server)
	sweep.runWokenPass(t, "the pass the target message woke").requireRest(t, sweep.clock)
	if row := readSuggestionOutcome(t, sweep.server, sweep.source, sweep.target); row.Outcome != "acted_on" || row.Detail != "the suggested issue was updated directly" {
		t.Fatalf("outcome = %+v; want acted_on with the direct-update detail", row)
	}
}

// An agent that comments on what it filed and, moments later, updates the suggested issue acted
// on the suggestion. The comment wakes the sweep at once, but an event is judged by only once it
// is settle old, by which time the update is written too, so the rules see both and the acted_on
// rules run before the overridden one: the comment is not judged alone as an override.
//
// The settle is pastTheRun, longer than any run of this test binary, so the test and not the
// machine's speed decides when it has passed. The test moves the fake to the pass the comment
// earns and checks that the pass read through the comment without judging it alone. It posts the
// update and ages every event and suggestion together on the database's clock, preserving their
// order. Only then does it move the fake to the pass the update earns, which judges both writes.
func TestWritesMomentsApartAreJudgedTogetherAsActedOn(t *testing.T) {
	t.Parallel()
	const settle = pastTheRun
	sweep := startIdleSweep(t, "OTOGETHER", settle)
	seedOutcomeSuggestion(t, sweep.database, sweep.source, sweep.target, model.Actor{Kind: "user", ID: "alice"})

	postOutcomeMessage(t, sweep.handler, sweep.source, "alice", "Looking into this here first.")
	comment := newestEventID(t, sweep.database, sweep.source, "message.created")
	safeHorizon(t, sweep.server)
	wait := sweep.runWokenPass(t, "the pass the source comment woke")
	if through := sweep.counter.readThrough(); through < comment {
		t.Fatalf("the sweep committed a page through %d; want at least %d, the source comment's id", through, comment)
	}
	if earliest := sweep.clock.Now().Add(suggestionOutcomeSchedule.minGap); !wait.armed || !wait.at.After(earliest) || wait.at.After(sweep.clock.Now().Add(settle)) {
		t.Fatalf("the young pass next waits at %+v; want a settle timer after %v and within %v of the fake's moment", wait, earliest, settle)
	}
	if row := readSuggestionOutcome(t, sweep.server, sweep.source, sweep.target); row.Outcome != "ignored" {
		t.Fatalf("outcome = %+v once a page had read the comment; want it held back for its settle, not judged alone", row)
	}
	postOutcomeMessage(t, sweep.handler, sweep.target, "alice", "Adding the new detail here instead.")

	ageSuggestionLog(t, sweep.database, 2*settle)
	safeHorizon(t, sweep.server)
	sweep.runWokenPass(t, "the pass the target update woke").requireRest(t, sweep.clock)
	if row := readSuggestionOutcome(t, sweep.server, sweep.source, sweep.target); row.Outcome != "acted_on" {
		t.Fatalf("outcome = %+v; want acted_on, the update written moments after the comment", row)
	}
}

// newestEventID is the id of the newest event of eventType on issueKey.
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

// ageSuggestionLog moves the created_at of every event and every suggestion of database back by,
// in one statement: a pass then reads each as that much older, with their order and the gaps
// between them as they were, as if by had passed. A suggestion is judged by events written after
// it, so the two tables move together.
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

// A suggestion younger than settle is not judged, whatever older event a page carries: here
// another person's message on the suggested issue, written before the suggestion, is settle old at
// a pass while the suggestion is not. The agent comments on what it filed and, moments later,
// updates the suggested issue; judged at the older event's turn, the comment alone would read as an
// override. Judged once it is settle old, the rules see both writes, and it is acted_on.
//
// A pass reads every age against now(), its transaction's start. The young pass's transaction
// starts once the other person's message is settle old and before the suggestion is recorded, so
// that pass reads the message as settled and the suggestion and the comment after it as younger
// than settle, however long the writes and the safe horizon between take. It takes no transaction
// id until the pass locks the cursor, so it holds back neither those writes nor that horizon.
func TestAYoungSuggestionIsNotJudgedByAnOlderEventOfItsIssues(t *testing.T) {
	t.Parallel()
	const settle = 2 * time.Second
	ctx := context.Background()
	handler, database, deps := newTestServer(t, testServerOptions{})
	srv := directServer(deps)
	createSuggestionProject(t, handler, "OYOUNG")
	target := createOutcomeIssue(t, handler, "OYOUNG", "Target issue")
	source := createOutcomeIssue(t, handler, "OYOUNG", "Source issue")
	if err := sweepSuggestionOutcomes(t, srv); err != nil {
		t.Fatalf("first sweep: %v", err)
	}
	// Filing the source recorded suggestions of its own; the test judges only the one it seeds.
	if _, err := database.Pool.Exec(ctx, `delete from write_suggestions where source_issue_key = $1`, source); err != nil {
		t.Fatalf("clear the suggestions filing recorded: %v", err)
	}

	postOutcomeMessage(t, handler, target, "bob", "A note of my own on the target.")
	older := lastEventID(t, database)
	ageSuggestionLog(t, database, settle)
	pass, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the young pass's transaction: %v", err)
	}
	defer func() { _ = pass.Rollback(context.Background()) }()
	seedOutcomeSuggestion(t, database, source, target, model.Actor{Kind: "user", ID: "alice"})
	postOutcomeMessage(t, handler, source, "alice", "Looking into this here first.")

	safe := safeHorizon(t, srv)
	if _, _, err := judgeSuggestionPage(ctx, pass, safe, suggestionOutcomePage, settle); err != nil {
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
	if _, err := sweepSuggestionOutcomePages(ctx, database.Pool, safeHorizon(t, srv), suggestionOutcomePage, settle); err != nil {
		t.Fatalf("sweep once the suggestion is settle old: %v", err)
	}
	if row := readSuggestionOutcome(t, srv, source, target); row.Outcome != "acted_on" {
		t.Fatalf("outcome = %+v; want acted_on, the update written moments after the comment", row)
	}
}

// A suggestion is recorded in a transaction of its own, after the write that offered it commits
// (persistSuggestions), and that transaction can stay open across a later write: the row carries
// a created_at from before an event it never saw - now() is the transaction's start - and becomes
// visible only after a pass has read that event and moved its cursor past it. The next pass
// judges it against that event all the same, with no further event written, because a suggestion
// no pass has swept is judged against all its events rather than only the page's.
func TestASuggestionCommittedAfterALaterStartedEventIsStillJudged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps := newTestServer(t, testServerOptions{})
	srv := directServer(deps)
	createSuggestionProject(t, handler, "ORACE")
	target := createOutcomeIssue(t, handler, "ORACE", "Target issue")
	source := createOutcomeIssue(t, handler, "ORACE", "Source issue")
	if err := sweepSuggestionOutcomes(t, srv); err != nil {
		t.Fatalf("first sweep: %v", err)
	}

	// The suggestion's transaction starts before the event, which is what makes its created_at
	// older than one, and takes no transaction id until it inserts below, so it holds back
	// neither the event's commit nor the safe horizon the pass between them reads.
	recording, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the suggestion's transaction: %v", err)
	}
	defer func() { _ = recording.Rollback(context.Background()) }()
	var began time.Time
	if err := recording.QueryRow(ctx, `select now()`).Scan(&began); err != nil {
		t.Fatalf("read the suggestion's transaction's start: %v", err)
	}
	// The event must postdate the suggestion's created_at, its transaction's start.
	awaitDatabasePast(t, database, began)
	postOutcomeMessage(t, handler, target, "alice", "Adding the new detail here instead.")

	if err := sweepSuggestionOutcomes(t, srv); err != nil {
		t.Fatalf("sweep before the suggestion commits: %v", err)
	}
	if cursor, last := outcomeCursor(t, database), lastEventID(t, database); cursor == nil || *cursor != last {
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

// A backlog longer than a page is read page after page within one sweep: the event that resolves
// the suggestion is on the third page of two events each, and one page alone reports itself full
// and leaves the suggestion pending.
func TestASweepReadsEveryPageOfABacklog(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(t.Context())
	handler, database, deps := newTestServer(t, testServerOptions{})
	srv := directServer(deps)
	createSuggestionProject(t, handler, "OPAGE")
	target := createOutcomeIssue(t, handler, "OPAGE", "Target issue")
	source := createOutcomeIssue(t, handler, "OPAGE", "Source issue")
	noise := createOutcomeIssue(t, handler, "OPAGE", "Unrelated issue")
	seedOutcomeSuggestion(t, database, source, target, model.Actor{Kind: "user", ID: "alice"})
	if err := sweepSuggestionOutcomes(t, srv); err != nil {
		t.Fatalf("first sweep: %v", err)
	}
	// Only the event log matters to pagination, so the unrelated events are appended to it
	// directly, in one transaction.
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the unrelated event writes: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	for range 4 {
		event := issueOwner(noise).event("message.created", model.Actor{Kind: "user", ID: "bob"}, map[string]any{"body": "Unrelated progress."})
		if _, err := deps.Events.Append(ctx, tx, event); err != nil {
			t.Fatalf("append an unrelated event: %v", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the unrelated events: %v", err)
	}
	postOutcomeMessage(t, handler, target, "alice", "Adding the new detail here instead.")

	const page = 2
	safe := safeHorizon(t, srv)
	full, _, err := judgeSuggestionPageInTransaction(ctx, database.Pool, safe, page, 0)
	if err != nil {
		t.Fatalf("one page: %v", err)
	}
	if !full {
		t.Fatal("a page of two out of five new events reported itself short")
	}
	if row := readSuggestionOutcome(t, srv, source, target); row.Outcome != "ignored" {
		t.Fatalf("outcome = %+v after the first page; want ignored, its event two pages on", row)
	}
	if _, err := sweepSuggestionOutcomePages(ctx, database.Pool, safe, page, 0); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if row := readSuggestionOutcome(t, srv, source, target); row.Outcome != "acted_on" {
		t.Fatalf("outcome = %+v after the sweep; want acted_on", row)
	}
	if cursor, last := outcomeCursor(t, database), lastEventID(t, database); cursor == nil || *cursor != last {
		t.Fatalf("cursor = %v after the sweep; want the last event id %d", cursor, last)
	}
}

// touchedPassCost is what one page of a later pass cost: its statements, and the rows it read
// from each table it reads (sequential reads plus live rows fetched through an index).
type touchedPassCost struct {
	statements       int64
	suggestionRows   int64
	eventRows        int64
	sequentialReads  int64
	resolvedAsWanted bool
}

// oldSuggestions is how many old suggestions the test seeds: half on an issue nothing
// writes to, half on an ask on a project document nothing writes to.
const oldSuggestions = 1000

// touchedPassFixture sets up both measurements on the same documents, issues and event log.
// The measured transactions are rolled back, so each sees the same page and cursor.
func touchedPassFixture(t *testing.T) func(pending bool) touchedPassCost {
	t.Helper()
	const project = "OCOST"
	ctx := context.Background()
	handler, database, deps := newTestServer(t, testServerOptions{})
	srv := directServer(deps)
	createSuggestionProject(t, handler, project)
	target := createOutcomeIssue(t, handler, project, "Target issue")
	source := createOutcomeIssue(t, handler, project, "Source issue")
	quietIssue := createOutcomeIssue(t, handler, project, "Quiet issue")
	quietDocument := createProjectDocument(t, handler, project, "Quiet notes", "# Quiet notes\n")
	activeDocument := createProjectDocument(t, handler, project, "Active notes", "# Active notes\n")
	asked := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+quietDocument.ID+"/asks", map[string]any{
		"question": "Which quiet option do we keep?",
	}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("open an ask on the quiet document: status=%d body=%s", asked.Code, asked.Body.String())
	}
	quietAsk := decodeBody[testAskWithSuggestions](t, asked).ID
	// The initial pass sweeps the old suggestions so none is fresh in the measured page.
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
	commented := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+activeDocument.ID+"/comments", map[string]any{
		"body": "Progress on the active notes.",
	}, "bob")
	if commented.Code != http.StatusCreated {
		t.Fatalf("comment on the active document: status=%d body=%s", commented.Code, commented.Body.String())
	}

	// Read outside the page's transaction: an observation of the horizon waits on every event
	// write of this database, this test's own included (events.Horizon.Await).
	safe := safeHorizon(t, srv)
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
		// Remove dead index entries left by the update, as autovacuum would. The two pages
		// have the same rows and differ only in whether the old ones are pending.
		if _, err := database.Pool.Exec(ctx, `vacuum analyze write_suggestions`); err != nil {
			t.Fatalf("vacuum write_suggestions: %v", err)
		}
		return measureTouchedPass(t, database.Pool, safe, source, target)
	}
}

// measureTouchedPass counts the page's own statements and table reads in its transaction.
// Use a fresh pool for each measurement so the second does not reuse the first's backend.
// Discourage sequential scans on these tiny test tables so a missing index still registers a
// sequential scan but an available one is used as it would be at production size. Disable JIT:
// compiling a penalized plan adds work that says nothing about how many rows were read.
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
	if _, _, err := judgeSuggestionPage(ctx, tx, safe, suggestionOutcomePage, 0); err != nil {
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
	// Read the verdict after the statistics so this query does not add to the page's row count.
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

// A thousand suggestions still pending on an issue nothing writes to cost a later pass nothing: the
// page that judges a new suggestion and the event that resolves it makes as many statements, and
// reads as many rows of write_suggestions and of events, with them as with none pending (the same
// thousand rows, resolved), and reads no table sequentially. The pass of the previous release read
// every pending row on every pass.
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

// safeHorizon is the safe horizon of srv's one events.Horizon once an observation taken during
// the call is proven safe (events.Horizon.Await), so it is at or above every event committed
// before the call: what a test that has just written what it wants read needs.
func safeHorizon(t *testing.T, srv *server) int64 {
	t.Helper()
	safe, err := srv.horizon().Await(t.Context())
	if err != nil {
		t.Fatalf("await the safe horizon: %v", err)
	}
	return safe
}

// suggestionOutcomeAt is when a suggestion was judged, nil while it is still pending.
func suggestionOutcomeAt(t *testing.T, srv *server, sourceIssueKey, suggestedID string) *time.Time {
	t.Helper()
	var at *time.Time
	if err := srv.deps.Store.Pool.QueryRow(context.Background(), `
		select outcome_at from write_suggestions where source_issue_key = $1 and suggested_id = $2
	`, sourceIssueKey, suggestedID).Scan(&at); err != nil {
		t.Fatalf("read when the suggestion was judged: %v", err)
	}
	return at
}

// An event that can still commit is never passed over. Transaction A appends an event on the
// suggested issue, the one that resolves the suggestion, and stays open while transaction B
// appends a later id and commits, so the highest committed id stands above an id that can still
// commit. A pass run then reads only up to the safe horizon (events.Horizon), which stays below
// A's id while A is open: it judges nothing, leaves the cursor below that id, and asks for a pass
// of its own exactly one sweep gap later on its clock rather than spinning on the gap above the horizon.
// Once A commits, the next pass reads its event and judges the suggestion by it, once. A pass
// reading `id > cursor` uncapped moves the cursor past A's event on the first pass, and the
// suggestion is then never judged.
func TestTheSuggestionSweepTrailsTheSafeHorizon(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, deps := newTestServer(t, testServerOptions{})
	srv := directServer(deps)
	createSuggestionProject(t, handler, "OHORIZON")
	target := createOutcomeIssue(t, handler, "OHORIZON", "Target issue")
	source := createOutcomeIssue(t, handler, "OHORIZON", "Source issue")
	other := createOutcomeIssue(t, handler, "OHORIZON", "Other issue")
	if err := sweepSuggestionOutcomes(t, srv); err != nil {
		t.Fatalf("first sweep: %v", err)
	}
	// Filing the source recorded suggestions of its own; the test judges only the one it seeds,
	// whose actor is the one appendOutOfOrder writes its events as.
	if _, err := database.Pool.Exec(ctx, `delete from write_suggestions where source_issue_key = $1`, source); err != nil {
		t.Fatalf("clear the suggestions filing recorded: %v", err)
	}
	seedOutcomeSuggestion(t, database, source, target, model.Actor{Kind: "session", ID: "seed"})

	fake := clocktest.New(fakeClockEpoch)
	schedule := sweepRunnerSchedule
	schedule.clock = fake
	low, _, commitLow := appendOutOfOrder(t, database, deps.Events, target, other)
	next, err := suggestionOutcomePass(ctx, database.Pool, srv.horizon(), schedule)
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
	if want := fake.Now().Add(schedule.minGap); !next.Equal(want) {
		t.Fatalf("the pass held above the horizon asked to run again at %v; want %v, one gap after the fake's moment", next, want)
	}

	commitLow()
	if safe := safeHorizon(t, srv); safe < low {
		t.Fatalf("the safe horizon is %d once event %d has committed; want it at or above that id", safe, low)
	}
	if _, err := suggestionOutcomePass(ctx, database.Pool, srv.horizon(), schedule); err != nil {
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
	if _, err := suggestionOutcomePass(ctx, database.Pool, srv.horizon(), schedule); err != nil {
		t.Fatalf("the pass after the suggestion was judged: %v", err)
	}
	if again := suggestionOutcomeAt(t, srv, source, target); judged == nil || again == nil || !again.Equal(*judged) {
		t.Fatalf("the suggestion was judged at %v and again at %v; want one judgement", judged, again)
	}
}

// The first pass of a just-started process starts at the newest event, not at 0. A fresh
// events.Horizon has proven nothing, and one snapshot never proves its own A (events.Horizon), so
// the one observation the first pass takes leaves H at 0. With the cursor still null, a pass that
// read that 0 as its safe horizon would move the cursor to the highest event id at or below it
// (startSuggestionCursor), which is 0, and every later pass would then page through the whole
// event log before reaching anything it has to judge.
func TestTheFirstPassOfAJustStartedProcessStartsAtTheNewestEvent(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	// srv's is the one events.Horizon of a process that has just started: on the store's horizon
	// pool, with nothing proven and no observation taken, as the server's is on its boot pass.
	srv := directServer(deps)
	createSuggestionProject(t, handler, "OSTART")
	target := createOutcomeIssue(t, handler, "OSTART", "Target issue")
	postOutcomeMessage(t, handler, target, "alice", "A message on the target issue")
	if cursor := outcomeCursor(t, database); cursor != nil {
		t.Fatalf("cursor = %d before any pass has run; want it null", *cursor)
	}

	newest := lastEventID(t, database)
	schedule := suggestionOutcomeSchedule
	if _, err := suggestionOutcomePass(t.Context(), database.Pool, srv.horizon(), schedule); err != nil {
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

// A second process leaves a held cursor alone rather than opening a transaction across the
// holder's wait. Its next pass still judges the page the holder left.
func TestAHeldSuggestionCursorDefersThePassWithoutWaiting(t *testing.T) {
	// Not parallel: the pass has a 100 ms wall-clock bound while another transaction holds the
	// cursor for six seconds.
	handler, database, deps := newTestServer(t, testServerOptions{})
	srv := directServer(deps)
	createSuggestionProject(t, handler, "OCURSOR")
	target := createOutcomeIssue(t, handler, "OCURSOR", "Target issue")
	source := createOutcomeIssue(t, handler, "OCURSOR", "Source issue")
	seedOutcomeSuggestion(t, database, source, target, model.Actor{Kind: "user", ID: "alice"})
	postOutcomeMessage(t, handler, target, "alice", "Act on the suggestion.")
	safe := safeHorizon(t, srv)
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select event_id from suggestion_outcome_cursor for update`); err != nil {
		t.Fatal(err)
	}
	released := make(chan error, 1)
	go func() {
		select {
		case <-time.After(6 * time.Second):
			released <- holder.Commit(ctx)
		case <-t.Context().Done():
		}
	}()
	// Warm the pass's connection before measuring the no-wait decision.
	if _, err := database.Pool.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	dueIn, err := sweepSuggestionOutcomePages(ctx, database.Pool, safe, suggestionOutcomePage, 0)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("pass behind the held cursor: %v", err)
	}
	if elapsed >= 100*time.Millisecond {
		t.Errorf("pass took %v behind the held cursor, want under 100ms", elapsed)
	}
	if dueIn <= 0 {
		t.Errorf("the held cursor returned no due time for another pass")
	}
	if row := readSuggestionOutcome(t, srv, source, target); row.Outcome != "ignored" {
		t.Errorf("the skipped page changed the outcome: %+v", row)
	}
	if err := testwait.Receive(t, "the cursor holder's commit", released); err != nil {
		t.Fatal(err)
	}
	if _, err := sweepSuggestionOutcomePages(ctx, database.Pool, safe, suggestionOutcomePage, 0); err != nil {
		t.Fatal(err)
	}
	if row := readSuggestionOutcome(t, srv, source, target); row.Outcome != "acted_on" {
		t.Errorf("the next pass did not judge the deferred page: %+v", row)
	}
}
