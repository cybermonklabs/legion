//go:build testhooks

package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/testgate"
)

// testResetInput is the body of POST /api/v1/_test/reset and POST /api/v2/_test/reset: the logins
// the reset leaves as people, each with a session at generation 0. Absent is defaultResetLogins.
type testResetInput struct {
	Logins []string `json:"logins"`
}

// defaultResetLogins are the people a reset that names none leaves: alice and bob, the logins
// every browser row may act as without signing in (e2e/api.ts's resetLogins).
var defaultResetLogins = []string{"alice", "bob"}

// resetTestDatabase is POST /api/v1/_test/reset and POST /api/v2/_test/reset, {logins?}: it puts
// the database the server runs on back to what the migrations, the servers' boot and the browser
// harness's people leave, and every event reader and cache of every process of this build back to
// what that database leaves them (resetForTest), then fills the search coverage counts on this
// process as a fresh boot's fill does, and answers {"ok": true}. The coverage routes answer only
// once a fill has ended (search_coverage_filled), and the counts loop writes that marker only at
// its start-time fill, which the reset emptied with the rest; so the fill runs here, before the
// answer, and the next row's coverage read finds the counts of the emptied tables. A failure
// answers 500 TEST_HOOK_FAILED naming what failed, or the answer of the call to every process
// that failed. It takes any credential, the shared agent token among them, so a harness whose
// server serves no dev sign-in resets as one that does. Test-only: mounted only under
// Deps.TestHooks.Enabled.
func (s *server) resetTestDatabase(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input testResetInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	logins := input.Logins
	if logins == nil {
		logins = defaultResetLogins
	}
	if err := s.resetForTest(r.Context(), logins); err != nil {
		var answered *testHookAnswer
		if errors.As(err, &answered) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(answered.status)
			_, _ = w.Write(answered.body)
			return
		}
		writeError(w, r, apicode.TestHookFailed, err.Error())
		return
	}
	if err := embedqueue.FillCoverage(r.Context(), s.deps.Store); err != nil {
		writeError(w, r, apicode.TestHookFailed, "fill the search coverage counts after the reset: "+err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, testHookOK{OK: true})
}

// testHookAnswer is a failure some process answered a call to every process with
// (callTestHookEverywhere, testHookFanout.callReset): the status and body the hook writes as they
// came.
type testHookAnswer struct {
	status int
	body   []byte
}

func (a *testHookAnswer) Error() string { return string(a.body) }

// resetForTest is the reset in its three phases, on this process and on every other process of
// this build, which the test reset lock names (testHookFanout.callReset).
//
// Phase 1 quiesces the documents of every process, of every build, as the quiesce hook does: each
// closes its live rooms and drains their settlements. Then each process of this build reads the
// generation of every horizon made on its store (horizonMarks), holds its block-index fence, and
// closes the test gate, which waits for every gated pass already inside it: this process first
// (holdForReset), then the others (hookHoldReaders). Phase 2 is the transaction
// (resetDatabaseForTest), run once, here. Phase 3 takes its outcome on each process. After a
// commit, each resets its readers, its caches and its registered components, checks that each
// horizon it read advanced, and opens the gate (finishReset): this process first, then the others
// (hookResetReaders). After a rollback, or a failure before the transaction, each only releases
// its fence and opens its gate (hookReleaseReaders), and nothing is reset anywhere. That clean-up
// runs on a bounded context of its own, so a client that gave up still releases every process.
func (s *server) resetForTest(ctx context.Context, logins []string) error {
	if status, body := s.callTestHookEverywhere(ctx, testHookCall{Hook: hookQuiesceDocuments}); status != http.StatusOK {
		return &testHookAnswer{status: status, body: body}
	}
	hold, err := s.holdForReset(ctx)
	if err != nil {
		return err
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), testHookTimeout)
	defer cancel()
	reset := rand.Text()
	committed := false
	defer func() {
		if committed {
			return
		}
		if err := s.finishReset(cleanup, hold, false); err != nil {
			slog.Warn("dispatch: the test reset hook's release after a failed reset", "error", err)
		}
		if err := s.callResetPeers(cleanup, testResetCall{Hook: hookReleaseReaders, Reset: reset}); err != nil {
			slog.Warn("dispatch: the test reset hook's release of the other processes after a failed reset", "error", err)
		}
	}()
	if err := s.callResetPeers(ctx, testResetCall{Hook: hookHoldReaders, Reset: reset}); err != nil {
		return err
	}
	if err := s.resetDatabaseForTest(ctx, logins); err != nil {
		return fmt.Errorf("reset the database: %w", err)
	}
	committed = true
	err = s.finishReset(cleanup, hold, true)
	if peers := s.callResetPeers(cleanup, testResetCall{Hook: hookResetReaders, Reset: reset}); err == nil {
		err = peers
	}
	return err
}

// callResetPeers sends call to every other process of this build (testHookFanout.callReset) and
// answers the failure one of them answered; a server with no fan-out has no other process.
func (s *server) callResetPeers(ctx context.Context, call testResetCall) error {
	if s.hooks.fanout == nil {
		return nil
	}
	if status, body := s.hooks.fanout.callReset(ctx, call); status != http.StatusOK {
		return &testHookAnswer{status: status, body: body}
	}
	return nil
}

// runResetHook is a reset message of another process of this build (testHookFanout.heardReset),
// acted on here, the process holding lock key key: the hold of Phase 1, kept under the reset's id
// until that reset's next message, or Phase 3 after a commit or after a rollback, on what the hold
// kept. A Phase 3 that finds no hold, the hold message having reached this process before it
// listened, resets as after a commit but neither releases a fence nor opens the gate, since it
// holds neither.
func (s *server) runResetHook(ctx context.Context, key int32, call testResetCall) (int, []byte) {
	fanout := s.hooks.fanout
	failed := func(err error) (int, []byte) {
		return testHookFailure(http.StatusInternalServerError, "TEST_HOOK_FAILED", "process "+strconv.Itoa(int(key))+": "+err.Error())
	}
	switch call.Hook {
	case hookHoldReaders:
		hold, err := s.holdForReset(ctx)
		if err != nil {
			return failed(err)
		}
		fanout.mu.Lock()
		fanout.resets[call.Reset] = hold
		fanout.mu.Unlock()
	case hookResetReaders, hookReleaseReaders:
		fanout.mu.Lock()
		hold := fanout.resets[call.Reset]
		delete(fanout.resets, call.Reset)
		fanout.mu.Unlock()
		if hold == nil {
			hold = &resetHold{}
		}
		if err := s.finishReset(ctx, hold, call.Hook == hookResetReaders); err != nil {
			return failed(err)
		}
	default:
		return testHookFailure(http.StatusInternalServerError, "TEST_HOOK_FAILED", "a process does not know the reset's message "+call.Hook)
	}
	return http.StatusOK, nil
}

// blockIndexResetFence is the document service's block-index fence across a test reset
// (docs.Service.HoldBlockIndexReset), which a document service of a test may lack.
type blockIndexResetFence interface {
	HoldBlockIndexReset()
	ReleaseBlockIndexReset(committed bool)
}

// resetHold is what Phase 1 holds on one process for the rest of a reset: the horizons made on
// its store with the generation each stood at, its block-index fence, nil once released or where
// the process has none, and whether it closed the test gate, which only an Open undoes.
type resetHold struct {
	horizons   []horizonMark
	fence      blockIndexResetFence
	gateClosed bool
}

// horizonMark is one horizon made on this server's store and the generation it stood at as the
// reset began.
type horizonMark struct {
	horizon    *events.Horizon
	site       string
	generation uint64
}

// holdForReset is Phase 1 on this process: it reads each horizon made on the server's store
// (horizonMarks), before the gate closes, so a reader the reset leaves out is named however its
// generation moves after; holds the block-index fence (docs.Service.HoldBlockIndexReset), so no
// tick commits a cursor across the reset; and closes the test gate, which waits for every gated
// pass inside it (testgate.Close), bounded by testHookTimeout on the server's clock. At that bound
// the gate is open again, the fence released, and the error names the labels still open.
func (s *server) holdForReset(ctx context.Context) (*resetHold, error) {
	hold := &resetHold{horizons: s.horizonMarks()}
	if fence, ok := s.deps.Docs.(blockIndexResetFence); ok {
		fence.HoldBlockIndexReset()
		hold.fence = fence
	}
	bound, cancel := s.clock().WithTimeout(ctx, testHookTimeout)
	defer cancel()
	if err := testgate.Close(bound); err != nil {
		_ = s.finishReset(ctx, hold, false)
		return nil, err
	}
	hold.gateClosed = true
	return hold, nil
}

// finishReset is Phase 3 on this process, on what its Phase 1 held. After a commit it moves the
// event stream relay onto the emptied log (eventStreamRelay.ResetForTest), starts the delivery
// hub's generation again (deliveryHub.ResetForTest), releases the block-index fence, which resets
// the block index's horizon (ReleaseBlockIndexReset(true)), forgets the caches
// (resetCachesForTest), resets every registered component (TestResetters.ResetEach: the block
// schema's install among them where main registered it), and checks that every horizon held
// advanced, all while the gate is still closed; then it opens the gate. After a rollback it resets
// nothing: it releases the fence with ReleaseBlockIndexReset(false) and opens the gate. It answers
// the first component that failed, else the horizons that did not advance.
func (s *server) finishReset(ctx context.Context, hold *resetHold, committed bool) error {
	if !committed {
		if hold.fence != nil {
			hold.fence.ReleaseBlockIndexReset(false)
		}
		if hold.gateClosed {
			testgate.Open()
		}
		return nil
	}
	if s.eventRelay != nil {
		s.eventRelay.ResetForTest()
	}
	if s.deliveryHub != nil {
		s.deliveryHub.ResetForTest()
	}
	if hold.fence != nil {
		hold.fence.ReleaseBlockIndexReset(true)
	}
	s.resetCachesForTest()
	err := s.deps.TestHooks.Resetters.ResetEach(ctx)
	if err == nil {
		err = hold.unadvanced()
	}
	if hold.gateClosed {
		testgate.Open()
	}
	return err
}

// horizonMarks reads every horizon made in this process (events.MadeHorizons) whose database is
// this server's store, its request pool or its horizon pool, with the generation it stands at.
// Each reader of the event log on this server reads through one of them, so a reset that leaves
// one on its generation left that reader on the emptied log (resetHold.unadvanced).
func (s *server) horizonMarks() []horizonMark {
	if s.deps.Store == nil {
		return nil
	}
	own := []events.HorizonDB{s.deps.Store.Pool}
	if pool, err := s.deps.Store.Pool.Horizon(); err == nil {
		own = append(own, pool)
	}
	var marks []horizonMark
	for _, made := range events.MadeHorizons() {
		if slices.Contains(own, made.DB) {
			marks = append(marks, horizonMark{horizon: made.Horizon, site: made.Site, generation: made.Horizon.Generation()})
		}
	}
	return marks
}

// unadvanced is the error naming, by its creation site, each horizon of the hold whose generation
// has not moved since Phase 1 read it, nil when every one has.
func (h *resetHold) unadvanced() error {
	var stale []string
	for _, mark := range h.horizons {
		if mark.horizon.Generation() <= mark.generation {
			stale = append(stale, mark.site)
		}
	}
	if len(stale) == 0 {
		return nil
	}
	return fmt.Errorf("the reset left the event horizon made at %s on the generation it read before the reset", strings.Join(stale, ", "))
}

// resetDatabaseForTest runs the reset's transaction (resetDatabaseBlock) for logins and answers nil
// once it has committed, or the error that ended it, with every write it made rolled back. The
// block reads its inputs from settings of its own transaction (resetSettings): a DO block takes no
// parameter. Its waits run on ctx, so a client that gives up cancels the statement and with it
// every lock the transaction took.
func (s *server) resetDatabaseForTest(ctx context.Context, logins []string) error {
	if s.deps.Store == nil {
		return errors.New("the server runs on no database")
	}
	encoded, err := json.Marshal(logins)
	if err != nil {
		return fmt.Errorf("encode the logins: %w", err)
	}
	failAfterSequences := "off"
	if s.hooks.resetFailAfter.Load() {
		failAfterSequences = "on"
	}
	tx, err := s.deps.Store.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the reset: %w", err)
	}
	// A no-op once the transaction has committed.
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, resetSettings, string(encoded), s.deps.BuildCommit, refs.BlockIndexMarkingRule, failAfterSequences); err != nil {
		return fmt.Errorf("set the reset's inputs: %w", err)
	}
	if _, err := tx.Exec(ctx, resetDatabaseBlock); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the reset: %w", err)
	}
	return nil
}

// resetSettings hands resetDatabaseBlock its inputs, as settings of the reset's own transaction:
// the logins as a JSON array, the commit this process was built from, whose block-index cursor the
// block writes at event 0, the marking rule that cursor carries, and whether the test's fault knob
// (serverHooks.resetFailAfter) fails the block after its sequence statements.
const resetSettings = `
	select set_config('dispatch_test_reset.logins', $1, true),
		set_config('dispatch_test_reset.build_commit', $2, true),
		set_config('dispatch_test_reset.marking_rule', $3::bigint::text, true),
		set_config('dispatch_test_reset.fail_after_sequences', $4, true)`

// resetElapsedMs is the milliseconds since the block's phase_start, in its own SQL.
const resetElapsedMs = "round(1000 * extract(epoch FROM clock_timestamp() - phase_start))"

// resetDatabaseBlock is the reset's transaction, one PL/pgSQL block. After it the database holds
// what the migrations, the servers' boot and the harness's people leave, and every table it reads
// from the catalog, so a table or a sequence a later migration adds is emptied or restarted with no
// change here.
//
// What it keeps:
//   - The boot's rows, never emptied and never written: the migration ledger (schema_migrations),
//     the dashboard builds and assets every process publishes at boot (dashboard_builds,
//     dashboard_assets, dashboard_build_assets), the registry of live processes (server_processes)
//     and the build announcement a stamped fleet writes at boot (server_build_announcements); and
//     the rows of live processes and of state outside the database: each live holder's lease
//     (duty_holds), the boot fix's record (parent_status_fix), the owner lock's mark of an earlier
//     build (owner_lock_legacy_mark) and the outbox's position in the NATS stream
//     (outbox_kept_expiry_cursor). A sequence such a table owns stays where it stands.
//   - The migrations' marker rows of the four backfills and fills that ran once
//     (document_search_backfill, embeddings_project_key_backfill, session_titles_backfill,
//     priority_members_fill), as they stand.
//   - The singletons a reader keeps its place in, reset in place rather than emptied, since a
//     reader locks or updates the one row: suggestion_outcome_cursor, embeddings_rate_limit,
//     search_items_fill and block_index_event_cursors, where this process's build gets its row at
//     event 0 so its block index reads the reset log from its first event.
//   - The block schema's rows of the node and tuple store (graph_nodes, graph_tuples: kind or
//     from_kind supertag or attribute), which the migrations seed; every other row of the two is
//     emptied. Where the graph seed hook saved the migrated rows before it changed them
//     (e2e_migrated_schema_nodes, e2e_migrated_schema_tuples, each tuple with its seq), those rows
//     are put back and the copies dropped.
//
// What it restores: the served builds a row retired (e2e_retired_builds, whose rows hold each
// build's entry and first start before the retire), the process rows a row moved to another
// build (e2e_moved_processes, whose rows hold each process's instance and dashboard_build before
// the move), and the trigger that holds a document's appends (failed_room_hold), each of which a
// row that never reached its own clean-up leaves behind.
//
// Every other table of public is emptied. Its order:
//
//  1. SET CONSTRAINTS ALL IMMEDIATE, so the deferred constraint triggers (the comment watermarks')
//     fire at their statement rather than at the commit, after the last delete pass.
//  2. The locks. The block takes ACCESS EXCLUSIVE on every table it writes, the emptied ones, the
//     store's two and the singletons, and then the delivery change log's lock (6900, 0) that every
//     delivery writer takes (delivery/changes.go, lockChangesStatement), with
//     pg_try_advisory_xact_lock. It never waits while it holds one of them: each try takes them
//     all with NOWAIT; when one is held, the try lets go of every lock it took, which a rolled-back
//     exception block does for an advisory lock as for a table's, and the next try first waits for
//     that one lock while it holds none, so its wait closes no cycle with a server request or a
//     sweep, whichever order that takes its locks in. Each wait for a held lock is bounded at
//     100 ms (lock_timeout), and retries on lock_not_available with the request's context as the
//     overall bound, so a reader queued behind the reset's ACCESS EXCLUSIVE request waits at most
//     100 ms a try; lock_timeout returns to 0 once the loop holds every lock, before the delete
//     passes.
//  3. The delete passes. Each probes every emptied table and deletes those holding rows in one
//     statement, whose NO ACTION foreign keys are checked at its end. A delete fires row triggers
//     that write into tables already emptied (the delivery tables' change log, the search queues,
//     the reference forms owed, the coverage counts, the comment watermarks), so the passes repeat
//     until one finds every table empty, at most four deletes.
//  4. The store's own rows, then the restores, then the singletons in place, and a notice on
//     githubreads.Channel, on which every process's copy of github_read_attempts reloads it, which
//     a delete does not send.
//  5. The sequences. Each sequence an emptied table owns, and each standalone sequence of public
//     that no table owns and no column default of a kept table names, restarts where the
//     migrations left it, with ALTER SEQUENCE ... RESTART. A sequence of a partly kept table (the
//     store's) is rewound to the greatest value its kept rows hold, M: RESTART WITH M and then
//     nextval, which leaves it called at M, where the migrations' inserts left it; with no kept row
//     it restarts. Never setval: PostgreSQL does not undo a setval when its transaction rolls back,
//     so a reset that aborted after one would hand out the keys of the rows the rollback brought
//     back, where a RESTART is undone with its transaction. A sequence a delete trigger advanced
//     stands above its rows after a rollback, which reuses no key.
//  6. The harness's people, each a person with a session at generation 0, as a sign-in leaves them
//     (PgSessionStore.EnsureSession), so a cookie minted before the reset authenticates again.
//
// The block keeps a record of itself in the server's log, which nothing but the shard record reads
// (.github/scripts/dispatch-browser-shard-record.sh): each phase ends with a line of its own at
// LOG, `reset: <phase> ...`, with the phase's time, and the probe's names how many rows each table
// it empties held at its start. The last line, `reset: people and sessions <ms> ms; the block <ms>
// ms`, is the one that script counts as a reset and orders by the block's time, so its words are
// that script's. A login that may not raise log_min_error_statement has the server write the whole
// block after each of those lines; one that may sets it to panic for this transaction. The lines a
// reader of a reset that hangs needs, the table it waits for and who holds it, are raised at
// WARNING. Where the login may load auto_explain, a statement of the block that runs longer than a
// second writes its plan, with each trigger's time, into the server's log. The block discards the
// plans its connection keeps (DISCARD PLANS), so each foreign key check is planned for the tables
// as the reset finds them, not on a plan an earlier reset left when they held a few rows.
const resetDatabaseBlock = `DO $reset$
DECLARE
  reset_logins text[] := ARRAY(
    SELECT jsonb_array_elements_text(current_setting('dispatch_test_reset.logins')::jsonb));
  own_commit text := current_setting('dispatch_test_reset.build_commit');
  own_rule integer := current_setting('dispatch_test_reset.marking_rule')::integer;
  fail_after_sequences boolean := current_setting('dispatch_test_reset.fail_after_sequences')::boolean;
  kept text[] := ARRAY['schema_migrations', 'dashboard_builds', 'dashboard_assets',
    'dashboard_build_assets', 'server_processes', 'server_build_announcements', 'duty_holds',
    'parent_status_fix', 'owner_lock_legacy_mark', 'outbox_kept_expiry_cursor',
    'document_search_backfill', 'embeddings_project_key_backfill', 'session_titles_backfill',
    'priority_members_fill'];
  in_place text[] := ARRAY['suggestion_outcome_cursor', 'embeddings_rate_limit',
    'search_items_fill', 'block_index_event_cursors'];
  partly_kept text[] := ARRAY['graph_nodes', 'graph_tuples'];
  targets regclass[];
  partly regclass[];
  locked regclass[];
  target regclass;
  contended regclass;
  last_contended regclass;
  change_log_refused boolean := false;
  last_change_log_refused boolean := false;
  holders text;
  probe text;
  holding regclass[];
  deletes text[];
  counts text[] := '{}';
  held bigint;
  passes int := 0;
  tries int := 0;
  restarted int := 0;
  sequence_name regclass;
  start_value bigint;
  sequence_last bigint;
  sequence_called boolean;
  owner_table regclass;
  owner_column name;
  greatest_kept bigint;
  copied_columns text;
  reset_start timestamptz := clock_timestamp();
  phase_start timestamptz := clock_timestamp();
BEGIN
  EXECUTE 'SET CONSTRAINTS ALL IMMEDIATE';
  -- set_config's third argument makes each setting this transaction's alone.
  BEGIN
    PERFORM set_config('log_min_error_statement', 'panic', true);
  EXCEPTION WHEN insufficient_privilege THEN
    NULL;
  END;
  PERFORM set_config('lock_timeout', '0', true);
  EXECUTE 'DISCARD PLANS';
  BEGIN
    EXECUTE 'LOAD ''auto_explain''';
    PERFORM set_config('auto_explain.log_min_duration', '1000', true);
    PERFORM set_config('auto_explain.log_nested_statements', 'on', true);
    PERFORM set_config('auto_explain.log_analyze', 'on', true);
    PERFORM set_config('auto_explain.log_triggers', 'on', true);
  EXCEPTION WHEN insufficient_privilege OR undefined_file THEN
    RAISE LOG 'reset: no statement plans: %', SQLERRM;
  END;

  SELECT coalesce(array_agg(to_regclass(format('public.%I', tablename)) ORDER BY tablename), '{}')
    INTO targets
    FROM pg_tables
    WHERE schemaname = 'public' AND tablename <> ALL (kept || in_place || partly_kept)
      AND tablename NOT LIKE 'e2e\_%';
  SELECT coalesce(array_agg(to_regclass(format('public.%I', listed))), '{}') INTO partly
    FROM unnest(partly_kept) listed;
  SELECT array_agg(rel ORDER BY rel::text) INTO locked
    FROM unnest(targets || partly || ARRAY(
      SELECT to_regclass(format('public.%I', listed)) FROM unnest(in_place) listed)) rel
    WHERE rel IS NOT NULL;

  PERFORM set_config('lock_timeout', '100ms', true);
  LOOP
    tries := tries + 1;
    -- A failed try rolls back this block, releasing every lock it took, the advisory one too.
    BEGIN
      IF change_log_refused THEN
        target := NULL;
        PERFORM pg_advisory_xact_lock(6900, 0);
      ELSIF contended IS NOT NULL THEN
        target := contended;
        EXECUTE format('LOCK TABLE %s IN ACCESS EXCLUSIVE MODE', contended);
      END IF;
      FOREACH target IN ARRAY locked LOOP
        EXECUTE format('LOCK TABLE %s IN ACCESS EXCLUSIVE MODE NOWAIT', target);
      END LOOP;
      target := NULL;
      IF NOT pg_try_advisory_xact_lock(6900, 0) THEN
        RAISE EXCEPTION USING ERRCODE = 'lock_not_available';
      END IF;
      EXIT;
    EXCEPTION WHEN lock_not_available THEN
      contended := target;
      change_log_refused := target IS NULL;
    END;
    IF contended IS DISTINCT FROM last_contended
        OR change_log_refused <> last_change_log_refused
        OR tries IN (1, 10, 50, 100)
        OR tries % 500 = 0 THEN
      -- Each granted lock on what this try met is one that refused it. A relation's oid and an
      -- advisory key name it within its database alone.
      SELECT string_agg(DISTINCT format('%s (%s, %s, pid %s, %s)',
               left(regexp_replace(a.query, '\s+', ' ', 'g'), 120), l.mode, a.state, a.pid,
               coalesce(nullif(a.application_name, ''), 'no application name')), '; ')
        INTO holders
        FROM pg_locks l JOIN pg_stat_activity a ON a.pid = l.pid
        WHERE l.granted AND l.pid <> pg_backend_pid()
          AND l.database = (SELECT oid FROM pg_database WHERE datname = current_database())
          AND CASE WHEN change_log_refused
            THEN l.locktype = 'advisory' AND l.classid = 6900 AND l.objid = 0 AND l.objsubid = 2
            ELSE l.relation = contended END;
      RAISE WARNING 'reset: waiting for % to lock it; held by: %',
        coalesce(contended::text, 'the delivery change log''s lock (6900, 0)'),
        coalesce(holders, 'a transaction that ended before this read');
    END IF;
    last_contended := contended;
    last_change_log_refused := change_log_refused;
  END LOOP;
  PERFORM set_config('lock_timeout', '0', true);
  RAISE LOG 'reset: lock % ms, % tries', ` + resetElapsedMs + `, tries;
  phase_start := clock_timestamp();

  -- One probe of every emptied table, naming those that hold rows.
  SELECT 'SELECT array_remove(ARRAY[' || string_agg(
      format('CASE WHEN EXISTS (SELECT 1 FROM %s) THEN %L::regclass END', rel, rel::text), ', ')
      || ']::regclass[], NULL)'
    INTO probe
    FROM unnest(targets) rel;
  LOOP
    EXECUTE probe INTO holding;
    IF passes = 0 THEN
      FOREACH target IN ARRAY holding LOOP
        EXECUTE format('SELECT count(*) FROM %s', target) INTO held;
        counts := counts || format('%s=%s', target, held);
      END LOOP;
      SELECT count(*) INTO held FROM graph_tuples WHERE from_kind NOT IN ('supertag', 'attribute');
      counts := counts || format('graph_tuples=%s', held);
      SELECT count(*) INTO held FROM graph_nodes WHERE kind NOT IN ('supertag', 'attribute');
      counts := counts || format('graph_nodes=%s', held);
      RAISE LOG 'reset: probe % ms; rows at the start: %', ` + resetElapsedMs + `,
        array_to_string(counts, ' ');
      phase_start := clock_timestamp();
    END IF;
    EXIT WHEN cardinality(holding) = 0;
    IF passes = 4 THEN
      RAISE EXCEPTION 'reset: tables still held rows after % delete passes: %', passes, holding;
    END IF;
    -- One statement: a NO ACTION reference is checked at its end, when every delete is done, so
    -- no order among them is needed. Every CTE of a data-modifying WITH runs.
    SELECT array_agg(format('d%s AS (DELETE FROM %s)', ordinal, rel)) INTO deletes
      FROM unnest(holding) WITH ORDINALITY AS holds(rel, ordinal);
    EXECUTE 'WITH ' || array_to_string(deletes, ', ') || ' SELECT 1';
    passes := passes + 1;
    RAISE LOG 'reset: delete pass % % ms, % tables', passes, ` + resetElapsedMs + `,
      cardinality(holding);
    phase_start := clock_timestamp();
  END LOOP;

  -- The store, after the projections whose foreign keys name its nodes.
  DELETE FROM graph_tuples WHERE from_kind NOT IN ('supertag', 'attribute');
  DELETE FROM graph_nodes WHERE kind NOT IN ('supertag', 'attribute');
  IF to_regclass('public.e2e_migrated_schema_nodes') IS NOT NULL THEN
    DELETE FROM graph_nodes WHERE kind IN ('supertag', 'attribute');
    SELECT string_agg(quote_ident(attname), ', ' ORDER BY attnum) INTO copied_columns
      FROM pg_attribute
      WHERE attrelid = to_regclass('public.e2e_migrated_schema_nodes') AND attnum > 0
        AND NOT attisdropped;
    EXECUTE format('INSERT INTO graph_nodes (%1$s) SELECT %1$s FROM public.e2e_migrated_schema_nodes',
      copied_columns);
    DROP TABLE public.e2e_migrated_schema_nodes;
  END IF;
  IF to_regclass('public.e2e_migrated_schema_tuples') IS NOT NULL THEN
    DELETE FROM graph_tuples WHERE from_kind IN ('supertag', 'attribute');
    SELECT string_agg(quote_ident(attname), ', ' ORDER BY attnum) INTO copied_columns
      FROM pg_attribute
      WHERE attrelid = to_regclass('public.e2e_migrated_schema_tuples') AND attnum > 0
        AND NOT attisdropped;
    EXECUTE format('INSERT INTO graph_tuples (%1$s) SELECT %1$s FROM public.e2e_migrated_schema_tuples',
      copied_columns);
    DROP TABLE public.e2e_migrated_schema_tuples;
  END IF;
  RAISE LOG 'reset: the store % ms', ` + resetElapsedMs + `;
  phase_start := clock_timestamp();

  IF to_regclass('public.e2e_retired_builds') IS NOT NULL THEN
    UPDATE dashboard_builds b SET entry = kept_build.entry, first_started_at = kept_build.first_started_at
      FROM public.e2e_retired_builds kept_build WHERE b.build = kept_build.build;
    DROP TABLE public.e2e_retired_builds;
  END IF;
  IF to_regclass('public.e2e_moved_processes') IS NOT NULL THEN
    UPDATE server_processes p SET dashboard_build = moved.dashboard_build
      FROM public.e2e_moved_processes moved WHERE p.instance = moved.instance;
    DROP TABLE public.e2e_moved_processes;
  END IF;
  DROP TRIGGER IF EXISTS failed_room_hold ON doc_updates;
  DROP FUNCTION IF EXISTS failed_room_hold();

  UPDATE suggestion_outcome_cursor SET event_id = NULL;
  UPDATE embeddings_rate_limit SET tokens_available = 200000;
  UPDATE search_items_fill SET kind = '', id = '', done = true,
    completed_at = coalesce(completed_at, now());
  UPDATE block_index_event_cursors
    SET event_id = 0, another_build_seen = false, object_nodes_owed_at = NULL;
  INSERT INTO block_index_event_cursors
      (build_commit, event_id, marking_rule, another_build_seen, object_nodes_owed_at)
    VALUES (own_commit, 0, own_rule, false, NULL)
    ON CONFLICT DO NOTHING;
  PERFORM pg_notify('` + githubreads.Channel + `', 'reset');

  FOR sequence_name, owner_table, owner_column, start_value IN
    SELECT s.oid::regclass, d.refobjid::regclass, a.attname, p.seqstart
      FROM pg_class s
      JOIN pg_sequence p ON p.seqrelid = s.oid
      JOIN pg_depend d ON d.classid = 'pg_class'::regclass AND d.objid = s.oid
        AND d.refclassid = 'pg_class'::regclass AND d.deptype IN ('a', 'i')
      JOIN pg_attribute a ON a.attrelid = d.refobjid AND a.attnum = d.refobjsubid
      WHERE s.relkind = 'S' AND d.refobjid = ANY (partly::oid[])
      ORDER BY s.oid::regclass::text
  LOOP
    EXECUTE format('SELECT max(%I) FROM %s', owner_column, owner_table) INTO greatest_kept;
    EXECUTE format('SELECT last_value, is_called FROM %s', sequence_name)
      INTO sequence_last, sequence_called;
    IF greatest_kept IS NULL THEN
      IF sequence_called OR sequence_last <> start_value THEN
        EXECUTE format('ALTER SEQUENCE %s RESTART', sequence_name);
        restarted := restarted + 1;
      END IF;
    ELSIF NOT sequence_called OR sequence_last <> greatest_kept THEN
      EXECUTE format('ALTER SEQUENCE %s RESTART WITH %s', sequence_name, greatest_kept);
      PERFORM nextval(sequence_name);
      restarted := restarted + 1;
    END IF;
  END LOOP;
  FOR sequence_name, start_value IN
    SELECT s.oid::regclass, p.seqstart
      FROM pg_class s
      JOIN pg_sequence p ON p.seqrelid = s.oid
      WHERE s.relkind = 'S' AND s.relnamespace = 'public'::regnamespace
        AND CASE
          WHEN EXISTS (
            SELECT 1 FROM pg_depend d
              WHERE d.classid = 'pg_class'::regclass AND d.objid = s.oid
                AND d.refclassid = 'pg_class'::regclass AND d.deptype IN ('a', 'i'))
          THEN EXISTS (
            SELECT 1 FROM pg_depend d
              WHERE d.classid = 'pg_class'::regclass AND d.objid = s.oid
                AND d.refclassid = 'pg_class'::regclass AND d.deptype IN ('a', 'i')
                AND d.refobjid = ANY (targets::oid[]))
          ELSE NOT EXISTS (
            SELECT 1 FROM pg_depend d JOIN pg_attrdef def ON def.oid = d.objid
              WHERE d.classid = 'pg_attrdef'::regclass AND d.refclassid = 'pg_class'::regclass
                AND d.refobjid = s.oid AND d.deptype = 'n'
                AND def.adrelid <> ALL (targets::oid[]))
          END
      ORDER BY s.oid::regclass::text
  LOOP
    EXECUTE format('SELECT last_value, is_called FROM %s', sequence_name)
      INTO sequence_last, sequence_called;
    IF sequence_called OR sequence_last <> start_value THEN
      EXECUTE format('ALTER SEQUENCE %s RESTART', sequence_name);
      restarted := restarted + 1;
    END IF;
  END LOOP;
  RAISE LOG 'reset: sequences % ms, % restarted', ` + resetElapsedMs + `, restarted;
  phase_start := clock_timestamp();
  IF fail_after_sequences THEN
    RAISE EXCEPTION 'the test failed the reset after its sequence statements (resetFailAfter)';
  END IF;

  INSERT INTO people (email) SELECT login FROM unnest(reset_logins) login;
  INSERT INTO user_sessions (login, generation) SELECT login, 0 FROM unnest(reset_logins) login;
  RAISE LOG 'reset: people and sessions % ms; the block % ms', ` + resetElapsedMs + `,
    round(1000 * extract(epoch FROM clock_timestamp() - reset_start));
END
$reset$`
