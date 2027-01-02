package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"math"
	"net/url"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"
	pgparser "github.com/wasilibs/go-pgquery/parser"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/migrationid"
)

func testDatabaseURL(t *testing.T) string {
	t.Helper()
	databaseURL := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if databaseURL == "" {
		testdb.SkipOutsideCI(t, "DISPATCH_TEST_DATABASE_URL must be set to run Postgres store tests")
	}
	return databaseURL
}

// openTestStore returns a store on a database of the test's own at the newest schema, dropped
// when the test ends: a copy of the newest template (openMigratedTestStore(t, latestVersion)). A
// test that takes one needs no Migrate of its own, and no two stores it answers share a database
// (TestTwoOpenTestStoresAreTwoDatabases), so the test runs beside the others.
func openTestStore(t *testing.T) *Store {
	t.Helper()
	return openMigratedTestStore(t, latestVersion)
}

func openEmptyTestStore(t *testing.T) *Store {
	t.Helper()
	ctx := context.Background()
	adminURL := adminDatabaseURL(t)
	store, err := Open(ctx, testdb.DatabaseOn(t, adminURL.String(), "", "dispatch_test"))
	if err != nil {
		t.Fatalf("open isolated database: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the empty database's pool to come back, so the pool closes", store.Pool.Close)
	})
	store.FileSearch = FileSearchAll
	return withTestDeadline(t, letSitIdle(t, store))
}

func letSitIdle(t testing.TB, s *Store) *Store {
	t.Helper()
	config := s.Pool.Config()
	config.ConnConfig.RuntimeParams[idleTransactionSetting] = "0"
	if t.Name() == "TestAFirstTryThatGetsNoConnectionDoesNotCallItsProjectBusy" ||
		t.Name() == "TestAGraphIsNotBuiltBeforeItsFirstTryIsRecorded/a_write_holds_the_project" ||
		t.Name() == "TestAMigrationCancelsTheGraphInItsWayAndNoOther" {
		trace := &graphPoolTrace{fixture: t.Name(), borrowers: map[*pgx.Conn]graphPoolBorrower{}}
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, trace)
		s.graphPoolProbe = func(ctx context.Context, branch, graph string) (context.Context, func(error)) {
			return trace.observe(s.Pool.pgxFor(ctx), ctx, branch, graph)
		}
		t.Logf("GRAPH_POOL_ARMED database=%s max=%d", config.ConnConfig.Database, config.MaxConns)
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the test's pool without the idle limit: %v", err)
	}
	s.Pool.pool.Close()
	s.Pool.pool = pool
	return s
}

type graphPoolAcquisitionKey struct{}
type graphPoolAcquireStartKey struct{}
type graphPoolSnapshot struct {
	Max, Acquired, Idle, Constructing int32
	Canceled, New                     int64
}

func takeGraphPoolSnapshot(pool *pgxpool.Pool) graphPoolSnapshot {
	stats := pool.Stat()
	return graphPoolSnapshot{stats.MaxConns(), stats.AcquiredConns(), stats.IdleConns(), stats.ConstructingConns(), stats.CanceledAcquireCount(), stats.NewConnsCount()}
}

type graphPoolAcquisition struct {
	At, Elapsed        time.Duration
	Backend            uint32
	Deadline, Canceled bool
	SamePool           bool
	Before, After      graphPoolSnapshot
}
type graphPoolSpan struct {
	pool         *pgxpool.Pool
	Started      time.Time
	Before       graphPoolSnapshot
	Acquisitions []graphPoolAcquisition
}
type graphPoolAcquireStart struct {
	when     time.Time
	snapshot graphPoolSnapshot
}
type graphPoolBorrower struct {
	pool    *pgxpool.Pool
	backend uint32
	since   time.Time
	stack   []uintptr
}
type graphPoolTrace struct {
	fixture   string
	mu        sync.Mutex
	borrowers map[*pgx.Conn]graphPoolBorrower
}

func (*graphPoolTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}
func (*graphPoolTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (*graphPoolTrace) TraceAcquireStart(ctx context.Context, pool *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if _, ok := ctx.Value(graphPoolAcquisitionKey{}).(*graphPoolSpan); !ok {
		return ctx
	}
	return context.WithValue(ctx, graphPoolAcquireStartKey{}, graphPoolAcquireStart{time.Now(), takeGraphPoolSnapshot(pool)})
}
func (trace *graphPoolTrace) TraceAcquireEnd(ctx context.Context, pool *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	now := time.Now()
	trace.mu.Lock()
	defer trace.mu.Unlock()
	var backend uint32
	if data.Conn != nil {
		backend = data.Conn.PgConn().PID()
		stack := make([]uintptr, 32)
		count := runtime.Callers(2, stack)
		trace.borrowers[data.Conn] = graphPoolBorrower{pool, backend, now, stack[:count]}
	}
	if span, _ := ctx.Value(graphPoolAcquisitionKey{}).(*graphPoolSpan); span != nil {
		start, _ := ctx.Value(graphPoolAcquireStartKey{}).(graphPoolAcquireStart)
		span.Acquisitions = append(span.Acquisitions, graphPoolAcquisition{
			At: now.Sub(span.Started), Elapsed: now.Sub(start.when), Backend: backend,
			Deadline: errors.Is(data.Err, context.DeadlineExceeded), Canceled: errors.Is(data.Err, context.Canceled),
			SamePool: pool == span.pool, Before: start.snapshot, After: takeGraphPoolSnapshot(pool),
		})
	}
}
func (trace *graphPoolTrace) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	delete(trace.borrowers, data.Conn)
}
func (trace *graphPoolTrace) observe(pool *pgxpool.Pool, ctx context.Context, branch, graph string) (context.Context, func(error)) {
	span := &graphPoolSpan{pool: pool, Started: time.Now(), Before: takeGraphPoolSnapshot(pool)}
	return context.WithValue(ctx, graphPoolAcquisitionKey{}, span), func(err error) {
		now := time.Now()
		type holder struct {
			Backend uint32
			Held    time.Duration
			Stack   []string
		}
		trace.mu.Lock()
		holders := make([]holder, 0, len(trace.borrowers))
		for _, borrower := range trace.borrowers {
			if borrower.pool != pool {
				continue
			}
			item := holder{Backend: borrower.backend, Held: now.Sub(borrower.since)}
			frames := runtime.CallersFrames(borrower.stack)
			for {
				frame, more := frames.Next()
				item.Stack = append(item.Stack, fmt.Sprintf("%s:%d", frame.Function, frame.Line))
				if !more {
					break
				}
			}
			holders = append(holders, item)
		}
		acquisitions := slices.Clone(span.Acquisitions)
		after := takeGraphPoolSnapshot(pool)
		trace.mu.Unlock()
		data, _ := json.Marshal(struct {
			Fixture, Branch, Graph, Database, ErrorType string
			Elapsed                                     time.Duration
			Before, After                               graphPoolSnapshot
			Acquisitions                                []graphPoolAcquisition
			Holders                                     []holder
		}{trace.fixture, branch, graph, pool.Config().ConnConfig.Database, fmt.Sprintf("%T", err),
			now.Sub(span.Started), span.Before, after, acquisitions, holders})
		fmt.Printf("GRAPH_POOL_ACQUIRE %s\n", data)
	}
}

func withTestDeadline(t testing.TB, s *Store) *Store {
	s.locking.Deadline = testDeadline(t)
	return s
}

func testDeadline(t testing.TB) clock.Deadline {
	return pgmigrate.DeadlineForTest(testwait.GiveUpAt(t))
}

func randomDatabaseSuffix(t *testing.T) string {
	t.Helper()
	var bytes [8]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		t.Fatalf("random database suffix: %v", err)
	}
	return hex.EncodeToString(bytes[:])
}

// databaseNow is the database's clock as clock_timestamp() reads it on pool: the clock that stamps
// what a statement, a default or a trigger writes with now(), and that judges an expiry stored for
// it. A moment a test compares such a stamp with, or stages for the database to judge, is read
// here rather than off this process's clock, so no skew between the two clocks decides the row.
func databaseNow(t *testing.T, pool *Pool) time.Time {
	t.Helper()
	var now time.Time
	if err := pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}

// Dispatch's timestamps are UTC whatever zone the host runs in, because a time.Time marshals
// JSON in the zone it carries and every reader that compares a timestamp as a string reads that
// zone: a Pacific host answered "2026-10-01T17:00:01.12-07:00" where a UTC one answered
// "2026-10-02T00:00:01.12Z" for the same instant. pgx otherwise hands back a timestamptz in
// time.Local, which is never time.UTC - not even under TZ=UTC, where it is a location of its own
// named "UTC" - so this holds the connection to the zone rather than to the host's.
func TestScannedTimestampsCarryUTCWhateverTheHostZone(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	// Both wire formats: the pool's own (binary, the statement cache's) and the text one a
	// simple-protocol query answers, each with a scan plan of its own in pgx.
	for name, args := range map[string][]any{
		"binary": nil,
		"text":   {pgx.QueryExecModeSimpleProtocol},
	} {
		t.Run(name, func(t *testing.T) {
			var scanned, stored time.Time
			if err := store.Pool.QueryRow(ctx,
				`select now(), '2026-10-02T00:00:01.12Z'::timestamptz`, args...,
			).Scan(&scanned, &stored); err != nil {
				t.Fatalf("read a timestamptz: %v", err)
			}
			if scanned.Location() != time.UTC || stored.Location() != time.UTC {
				t.Fatalf("scanned in %s and %s, want both in %s",
					scanned.Location(), stored.Location(), time.UTC)
			}
			// What the server writes into JSON, which is what a client compares.
			if written := stored.Format(time.RFC3339Nano); written != "2026-10-02T00:00:01.12Z" {
				t.Fatalf("the stored instant reads back as %q, want 2026-10-02T00:00:01.12Z", written)
			}
		})
	}
}

func TestMigrateCreatesEmptySchemaAndIsIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("first migrate: %v", err)
	}
	// The first migrate of an empty database, which starts from the baseline where the set holds one,
	// records every version the set holds, the baseline's and those of the files it covers among
	// them, and nothing the next run refuses.
	assertRecordsEveryVersion(t, store)
	read, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read of the unapplied migrations: %v", err)
	}
	defer func() { _ = read.Rollback(ctx) }()
	unapplied, err := UnappliedMigrations(ctx, read)
	if err != nil {
		t.Fatalf("read the unapplied migrations: %v", err)
	}
	if len(unapplied) != 0 {
		t.Errorf("after the first migrate the database owes the versions %v, want none", unapplied)
	}
	migrations, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	covered := pgmigrate.CoveredWithoutFile(migrations)[0]
	if _, err := read.Exec(ctx, `delete from schema_migrations where version = $1`, covered); err != nil {
		t.Fatalf("take a covered version out of the record: %v", err)
	}
	var newest int
	if err := read.QueryRow(ctx, `delete from schema_migrations where version = (select max(version) from schema_migrations) returning version`).Scan(&newest); err != nil {
		t.Fatalf("take the newest version out of the record: %v", err)
	}
	unapplied, err = UnappliedMigrations(ctx, read)
	_ = read.Rollback(ctx)
	if err != nil {
		t.Fatalf("read the unapplied migrations without the two versions: %v", err)
	}
	if !slices.Equal(unapplied, []int{covered, newest}) {
		t.Errorf("without the records of the covered version %d and of version %d the database owes the versions %v, want those two alone", covered, newest, unapplied)
	}
	check, err := CheckVersions(ctx, store.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("check the recorded versions: %v", err)
	}
	if !check.OK() {
		var report strings.Builder
		check.Write(&report)
		t.Errorf("after the first migrate the version check is not OK:\n%s", report.String())
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("second migrate: %v", err)
	}

	expectedTables := []string{
		"people",
		"projects",
		"repo_projects",
		"issues",
		"issue_external_links",
		"artifacts",
		"artifact_versions",
		"artifact_version_forms",
		"doc_updates",
		"doc_snapshots",
		"doc_checkpoints",
		"doc_room_state",
		"asks",
		"comments",
		"messages",
		"message_deliveries",
		"delivery_intents",
		"refs",
		"reference_excerpt_freshness",
		"reference_excerpt_owed",
		"server_process_version_forms",
		"server_process_excerpts_owed_by_document",
		"server_process_keyword_spec_vectors",
		"server_process_fence_protocols",
		"server_process_rank_lock_order",
		"server_process_session_recording",
		"events",
		"event_delivery_state",
		"event_delivery_queue",
		"event_delivery_publications",
		"event_horizon",
		"event_recipients",
		"event_recipients_written",
		"event_recipients_catch_up",
		"user_issue_state",
		"user_agent_state",
		"document_blocks",
		"block_refs",
		"document_block_versions",
		"document_block_texts",
		"document_indexed_versions",
		"block_grammar_owed",
		"refs_grammar_owed",
		"document_scope_questions",
		"refs_forms_owed",
		"refs_store_forms_owed",
		"refs_result_forms_owed",
		"refs_one_source_owed",
		"refs_one_source_seed_owed",
		"refs_one_source_seed_cursor",
		"embedding_window_membership_repair",
		"embedding_window_membership_owed",
		"refs_decisions_forms_owed",
		"refs_decisions_forms_seed_owed",
		"comment_blocks",
		"message_blocks",
		"comment_block_texts",
		"comment_block_state",
		"message_block_state",
		"comment_block_refs",
		"message_block_refs",
		"document_search",
		"search_term_queue",
		"search_items",
		"search_items_queue",
		"handoffs",
		"post_body_history",
		"issue_sessions",
		"merge_bot_groups",
		"merge_bot_outcomes",
		"merge_bot_queue_reads",
	}
	assertDatabaseObjects(t, ctx, store.Pool, `
		select tablename
		from pg_tables
		where schemaname = current_schema()
	`, expectedTables)
	assertDatabaseObjectsAbsent(t, ctx, store.Pool, `
		select tablename
		from pg_tables
		where schemaname = current_schema()
	`, []string{
		"session_titles_backfill",
		"document_search_backfill",
		"issue_sessions_fill",
		"embeddings_project_key_backfill",
		"search_coverage_filled",
		"issue_resolved_fill",
		"search_items_fill",
		"priority_members_fill",
		"priority_members_fields_fill",
		"priority_members_order_fill",
		"parent_status_fix",
		"broker_revocations",
		"access_events_scrubbed",
	})

	expectedIndexes := []string{
		"issues_status_list_order",
		"issues_project_status_list_order",
		"issues_created_order",
		"issues_project_created_order",
		"pull_request_heads_merged_repository_merge_commit",
		"embeddings_embedded_model",
		"issue_external_links_url",
		"artifacts_one_primary",
		"asks_open",
		"comments_ask_id",
		"refs_to",
		"refs_to_on_purpose",
		"refs_from_on_purpose",
		"comment_block_refs_to_on_purpose",
		"meaning_vectors_owner_repairs_owner_idx",
		"graph_tuples_placed_in",
		"refs_excerpt_drift",
		"event_delivery_queue_fresh",
		"event_delivery_queue_retry",
		"event_delivery_queue_owner",
		"event_delivery_queue_oldest",
		"event_delivery_publications_time",
		"event_delivery_publications_created",
		"issues_search",
		"comments_search",
		"asks_search",
		"messages_search",
		"messages_in_reply_to",
		"issues_parent_key",
		"artifacts_issue_key",
		"asks_anchor_artifact",
		"asks_anchor_artifact_id",
		"comments_anchor_artifact",
		"ask_followers_ask_id_text",
		"ask_followers_session_id",
		"events_ask_answered_by_user",
		"comments_ask_replies_by_user",
		"document_blocks_node_id",
		"block_refs_to_source",
		"block_refs_from_node",
		"document_block_versions_owed",
		"block_grammar_owed_enqueued",
		"refs_grammar_owed_enqueued",
		"refs_forms_owed_enqueued",
		"refs_store_forms_owed_enqueued",
		"refs_result_forms_owed_enqueued",
		"refs_one_source_owed_enqueued",
		"refs_one_source_seed_owed_enqueued",
		"refs_decisions_forms_owed_enqueued",
		"refs_decisions_forms_seed_owed_enqueued",
		"comment_blocks_node_id",
		"comment_blocks_comment_id_text",
		"message_blocks_node_id",
		"message_blocks_message_id_text",
		"comment_block_state_owed",
		"message_block_state_owed",
		"comment_block_refs_to",
		"comment_block_refs_from_node",
		"message_block_refs_to",
		"message_block_refs_from_node",
		"comments_replies_to_block",
		"comments_direct_session_created",
		"comments_broadcast_position",
		"comments_naming_no_node",
		"comments_direct_roots",
		"session_projects_session_bytes",
		"agent_sessions_id_bytes",
		"session_reached_projects_session_bytes",
		"messages_replies_to_block",
		"events_person_words_with_declines",
		"events_post_text_changes",
		"comment_deliveries_session",
		"message_deliveries_session_taken",
		"delivery_intents_attempt",
		"delivery_intents_dedupe_id",
		"delivery_intents_pending",
		"delivery_intents_event_id",
		"delivery_intents_session_target",
		"event_recipients_key",
		"event_recipients_session",
		"event_recipients_unlisted",
		"event_recipients_deletable",
		"embeddings_window_owner",
		"asks_issue_key",
		"messages_issue_roots",
		"document_search_vector",
		"post_body_history_comment",
		"post_body_history_message",
		"events_artifact_version_number",
		"events_comment_created_id",
		"document_blocks_naming_no_node",
		"block_refs_naming_no_node",
		"person_answers_page",
		"person_nodes_page",
		"person_nodes_uncounted",
		"events_delivery_receipts",
		"events_backlog_moves",
		"doc_room_state_removed_at",
		"events_issue_ask_turns",
		"events_issue_status_marks",
		"merge_bot_groups_pass_at",
		"merge_bot_outcomes_ended_at",
		"events_issue_person_events",
		"events_issue_session_writes",
		"comments_direct_roots",
		"events_workflow_report_receipt",
		"user_threads_login_thread_part",
		"artifact_versions_without_words",
		"artifact_versions_session_lists",
		"comments_artifact_created",
		"refs_to_source",
		"comment_block_refs_to_source",
	}
	assertDatabaseObjects(t, ctx, store.Pool, `
		select indexname
		from pg_indexes
		where schemaname = current_schema()
	`, expectedIndexes)
	// Migration 20261101182440 drops asks_open_artifact, the partial index 0009 built for the one
	// read that lists a document's open asks: that read uses asks_artifact_id, which
	// api.TestTheAuditedReadsSearchTheirIndex holds it to. Migration 20261111002445 drops
	// events_person_words, the partial index 0145 built for the read that lists what people wrote
	// to a session: that read names a fifth event type now and reads
	// events_person_words_with_declines instead. Migration 20261114081436 drops
	// message_deliveries_session_created, 0147's index over a session's sent message deliveries:
	// the same read takes queued ones too and reads message_deliveries_session_taken instead.
	// Migration 20261120222733 drops block_refs_to, 0121's index of block_refs' targets on
	// (to_kind, to_id): block_refs_to_source (20261120222732) keys the same two columns and then
	// the citing document, so every read block_refs_to served reads through it.
	assertDatabaseObjectsAbsent(t, ctx, store.Pool, `
		select indexname
		from pg_indexes
		where schemaname = current_schema()
	`, []string{"asks_open_artifact", "events_person_words", "message_deliveries_session_created", "block_refs_to"})
	assertDatabaseObjects(t, ctx, store.Pool, `
		select viewname
		from pg_views
		where schemaname = current_schema()
	`, []string{"graph_edges", "event_delivery", "event_delivery_outstanding", "event_delivery_published"})

	// Every search column is filled by its table's BEFORE trigger (0057-0061), never by application code.
	assertDatabaseObjects(t, ctx, store.Pool, `
		select event_object_table
		from information_schema.triggers
		where trigger_schema = current_schema() and trigger_name = event_object_table || '_search'
		  and event_manipulation = 'INSERT'
	`, []string{"issues", "artifact_versions", "comments", "asks", "messages"})
	assertDatabaseObjectsAbsent(t, ctx, store.Pool, `
		select table_name
		from information_schema.columns
		where table_schema = current_schema() and column_name = 'search' and is_generated = 'ALWAYS'
	`, []string{"issues", "artifact_versions", "comments", "asks", "messages"})

	// The whole-text embedding triggers are gone: a document, a comment, a message and an ask
	// are embedded in windows of their blocks, which each indexer writes, and only an issue is
	// still embedded whole (the issues trigger and the issue-spec trigger on artifact_versions
	// stay).
	assertDatabaseObjects(t, ctx, store.Pool, `
		select trigger_name
		from information_schema.triggers
		where trigger_schema = current_schema() and trigger_name like '%_embeddings_enqueue'
	`, []string{"issues_embeddings_enqueue", "artifact_versions_issue_embeddings_enqueue"})
	assertDatabaseObjectsAbsent(t, ctx, store.Pool, `
		select trigger_name
		from information_schema.triggers
		where trigger_schema = current_schema()
	`, []string{
		"artifact_versions_embeddings_enqueue",
		"comments_embeddings_enqueue",
		"messages_embeddings_enqueue",
		"asks_embeddings_enqueue",
	})
	assertDatabaseObjectsAbsent(t, ctx, store.Pool, `
		select proname
		from pg_proc
		where pronamespace = current_schema()::regnamespace
	`, []string{
		"embeddings_enqueue_document",
		"embeddings_enqueue_comment",
		"embeddings_enqueue_message",
		"embeddings_enqueue_ask",
	})

	expectedConstraints := []string{
		"people_pkey",
		"projects_pkey",
		"projects_key_check",
		"projects_default_repo_check",
		"repo_projects_pkey",
		"repo_projects_project_fkey",
		"issues_pkey",
		"issues_project_key_fkey",
		"issues_project_key_number_key",
		"issues_parent_key_fkey",
		"issue_external_links_pkey",
		"issue_external_links_issue_key_fkey",
		"artifacts_pkey",
		"artifacts_issue_key_fkey",
		"artifacts_kind_check",
		"artifacts_primary_is_doc",
		"artifacts_project_key_fkey",
		"artifacts_ref_key_key",
		"artifacts_primary_has_issue",
		"artifact_versions_pkey",
		"artifact_versions_artifact_id_fkey",
		"artifact_versions_artifact_id_number_key",
		"doc_updates_pkey",
		"doc_updates_artifact_id_fkey",
		"doc_snapshots_pkey",
		"doc_snapshots_artifact_id_fkey",
		"doc_checkpoints_pkey",
		"doc_checkpoints_artifact_id_fkey",
		"asks_pkey",
		"asks_issue_key_fkey",
		"asks_state_check",
		"asks_resolution_state_check",
		"asks_answer_state_check",
		"asks_artifact_id_fkey",
		"asks_one_owner",
		"comments_pkey",
		"comments_issue_key_fkey",
		"comments_reply_to_fkey",
		"comments_ask_id_fkey",
		"messages_pkey",
		"messages_in_reply_to_fkey",
		"comments_artifact_id_fkey",
		"comments_one_owner_or_session",
		"messages_issue_key_fkey",
		"messages_issue_or_target",
		"message_deliveries_pkey",
		"message_deliveries_message_id_fkey",
		"message_deliveries_reply_id_fkey",
		"message_deliveries_delivery_check",
		"message_deliveries_state_check",
		"delivery_intents_pkey",
		"delivery_intents_post_kind_check",
		"delivery_intents_reason_check",
		"delivery_intents_state_check",
		"event_recipients_addressee_kind_check",
		"event_recipients_reason_check",
		"event_recipients_published_check",
		"event_recipients_role_check",
		"event_recipients_written_pkey",
		"event_recipients_catch_up_pkey",
		"event_recipients_catch_up_one_check",
		"event_delivery_state_pkey",
		"event_delivery_queue_pkey",
		"event_delivery_publications_pkey",
		"refs_pkey",
		"events_pkey",
		"events_issue_key_fkey",
		"events_issue_key_seq_key",
		"events_artifact_id_fkey",
		"events_one_owner",
		"events_artifact_id_seq_key",
		"user_issue_state_pkey",
		"user_issue_state_issue_key_fkey",
		"user_agent_state_pkey",
		"handoffs_pkey",
		"handoffs_issue_key_fkey",
		"handoffs_phase_check",
		"handoffs_version_check",
		"handoffs_issue_key_phase_version_key",
		"issue_sessions_pkey",
	}
	assertDatabaseObjects(t, ctx, store.Pool, `
		select conname
		from pg_constraint
		where connamespace = current_schema()::regnamespace
	`, expectedConstraints)
	assertDatabaseObjectsAbsent(t, ctx, store.Pool, `
		select conname
		from pg_constraint
		where connamespace = current_schema()::regnamespace
	`, []string{"artifacts_issue_key_slug_key"})

	assertRecordsEveryVersion(t, store)
}

// Dispatch's set hands its identifiers out the way the repository requires: its numbered
// migrations are 1 to the file its series closed at (migrationid's closings), each
// taken once and none above it, and every migration added since is named for the UTC moment its
// author created it, so two pull requests open at once cannot both claim one version;
// migrationid.Check says why.
func TestMigrationSetTakesNumbersThenTimestamps(t *testing.T) {
	t.Parallel()
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	versions := make(map[int]string, len(migrations))
	for _, migration := range migrations {
		versions[migration.Version] = migration.Name
	}
	for _, covered := range newestBaseline(t, migrations).Baseline.Covers {
		versions[covered.Version] = covered.Identity.Name
	}
	if err := migrationid.Check(versions); err != nil {
		t.Fatal(err)
	}
}

// Every file in Dispatch's migrations directory reaches the runner; pgmigratetest.CheckEmbedsEveryFile
// says why that needs a test.
func TestEveryMigrationFileIsEmbedded(t *testing.T) {
	t.Parallel()
	if err := pgmigratetest.CheckEmbedsEveryFile(migrationFiles, "migrations"); err != nil {
		t.Fatal(err)
	}
}

// The runner's textual reading of which tables a migration touches is held to the real set: every
// name it finds is a table the set itself creates.
func TestTouchedTablesOfEveryMigrationAreTablesTheSetCreates(t *testing.T) {
	t.Parallel()
	if err := pgmigratetest.CheckTouchedTablesAreKnown(migrationFiles, "migrations"); err != nil {
		t.Fatal(err)
	}
}

// The runner's first lock of every real migration, applied in order after the newest baseline, takes
// each existing table the migration locks in a mode an autovacuum blocks
// (pgmigratetest.CheckFirstLocksAgainstLocks): a statement form the patterns miss fails here,
// which no reading of names alone can catch.
func TestTheFirstLockOfEveryMigrationTakesEachTableItLocksInAModeAnAutovacuumBlocks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connectForTest(t, ctx, openEmptyTestStore(t))
	if err := pgmigratetest.CheckFirstLocksAgainstLocks(ctx, conn, migrationFiles, "migrations"); err != nil {
		t.Fatal(err)
	}
}

// An autovacuum that vacuums or analyzes a table holds SHARE UPDATE EXCLUSIVE on it, and
// 20261230193000_command_bar_follows_graph's LOCK TABLE … NOWAIT is refused behind that lock. The
// baseline's rows in graph_tuples and graph_nodes make an autovacuum due on a new database. The runner
// takes its first lock before that statement and waits for the holder. PostgreSQL cancels a routine
// autovacuum, one that does not prevent transaction ID wraparound, once it holds up a lock wait longer
// than deadlock_timeout, and the test server's deadlock_timeout (1 s) is below
// pgmigrate.FirstLockTimeout. The check applies each migration as the runner does
// (pgmigrate.Locking.Exec), so a holder of that lock on things that commits once the check waits for
// it does not fail the check.
func TestTheFirstLockCheckWaitsForAHolderOfTheLockAnAutovacuumTakes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	conn := connectForTest(t, ctx, store)
	holding := holdThingsAsAnAutovacuumDoes(t, ctx, conn, connectForTest(t, ctx, store))
	checked, done := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(done)
		checked <- pgmigratetest.CheckFirstLocksAgainstLocks(ctx, conn, nowaitOnThings, "migrations")
	}()
	// The check ends within its lock_timeouts, so a test that ends early waits for it before the
	// cleanups roll the holder back and close conn.
	t.Cleanup(func() { <-done })
	testwait.UntilBeforeAnswer(t, "the check to wait for a lock on things", "CheckFirstLocksAgainstLocks", checked, func() (struct{}, bool) {
		var waits bool
		err := store.Pool.QueryRow(ctx, `select exists (select from pg_locks
			where locktype = 'relation' and not granted and relation = 'public.things'::regclass
				and database = (select oid from pg_database where datname = current_database()))`).Scan(&waits)
		return struct{}{}, err == nil && waits
	})
	if err := holding.Commit(ctx); err != nil {
		t.Fatalf("commit the holder: %v", err)
	}
	if err := testwait.Receive(t, "the check to return", checked); err != nil {
		t.Fatalf("CheckFirstLocksAgainstLocks = %v, want nil once the holder commits", err)
	}
}

// The control of TestTheFirstLockCheckWaitsForAHolderOfTheLockAnAutovacuumTakes: a holder that does
// not end fails the check once the first lock's lock_timeout runs out, with the runner's
// *pgmigrate.LockTimeoutError, so the wait does not hide a lock that stays held.
func TestTheFirstLockCheckFailsWhileTheHolderStays(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	conn := connectForTest(t, ctx, store)
	holdThingsAsAnAutovacuumDoes(t, ctx, conn, connectForTest(t, ctx, store))
	err := pgmigratetest.CheckFirstLocksAgainstLocks(ctx, conn, nowaitOnThings, "migrations")
	if timedOut, ok := errors.AsType[*pgmigrate.LockTimeoutError](err); !ok || !timedOut.FirstLock {
		t.Fatalf("CheckFirstLocksAgainstLocks = %v, want the first lock's *pgmigrate.LockTimeoutError", err)
	}
}

// nowaitOnThings is a set of one migration that starts as 20261230193000_command_bar_follows_graph
// does: a LOCK TABLE … NOWAIT in a mode that SHARE UPDATE EXCLUSIVE conflicts with, on a table that
// the migration then alters.
var nowaitOnThings = fstest.MapFS{
	"migrations/0001_nowait.up.sql": {Data: []byte("lock table things in share row exclusive mode nowait; alter table things add column note text")},
}

// holdThingsAsAnAutovacuumDoes creates things through conn and answers an open transaction of
// holder that holds SHARE UPDATE EXCLUSIVE on things, as an autovacuum does on a table that it
// vacuums or analyzes.
func holdThingsAsAnAutovacuumDoes(t *testing.T, ctx context.Context, conn, holder *pgx.Conn) pgx.Tx {
	t.Helper()
	if _, err := conn.Exec(ctx, "create table things (id integer)"); err != nil {
		t.Fatalf("create things: %v", err)
	}
	holding, err := holder.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	t.Cleanup(func() { _ = holding.Rollback(context.Background()) })
	if _, err := holding.Exec(ctx, "lock table things in share update exclusive mode"); err != nil {
		t.Fatalf("lock things: %v", err)
	}
	return holding
}

// The first-lock check runs no baseline where the set holds the files that it covers: it applies
// each file of a set on an empty database in version order. Over failingBaselineSet, whose baseline fails where it runs,
// the check passes.
func TestTheFirstLockCheckRunsNoBaseline(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connectForTest(t, ctx, openEmptyTestStore(t))
	if err := pgmigratetest.CheckFirstLocksAgainstLocks(ctx, conn, failingBaselineSet(t), "migrations"); err != nil {
		t.Fatal(err)
	}
}

// The first-lock audit refuses a migration that locks an existing table, in a mode an autovacuum
// blocks, where the runner's first lock misses it, and its refusal names the migration, the table
// and both causes, touched.go's patterns and firstLockNames. reindex table takes SHARE, and comment
// on table SHARE UPDATE EXCLUSIVE, the weakest mode the audit counts, in statement forms the
// patterns do not read. truncate … cascade is a form they read, and it locks ACCESS EXCLUSIVE each
// table whose foreign key references the table it empties, others here, which firstLockNames leaves
// out.
func TestTheFirstLockAuditRefusesATableTheFirstLockMisses(t *testing.T) {
	t.Parallel()
	const things = "create table things (id integer, kind text)"
	for name, tc := range map[string]struct{ first, second, missed string }{
		"reindex table":    {first: things, second: "reindex table things", missed: "things"},
		"comment on table": {first: things, second: "comment on table things is 'what a thing is'", missed: "things"},
		"truncate cascade": {
			first:  "create table things (id integer primary key); create table others (id integer, thing integer references things)",
			second: "truncate things cascade",
			missed: "others",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := auditTwoMigrations(t, tc.first, tc.second)
			want := "migration 0002_second.up.sql locks " + tc.missed + " in "
			if err == nil || !strings.HasPrefix(err.Error(), want) || !strings.Contains(err.Error(), "touched.go") || !strings.Contains(err.Error(), "firstLockNames") {
				t.Fatalf("CheckFirstLocksAgainstLocks = %v, want an error starting %q that points at touched.go and firstLockNames", err, want)
			}
		})
	}
}

// The first-lock audit accepts what the runner's first lock takes and what no autovacuum blocks:
// a table the migration alters or whose policy it changes; a partition and an inheritance child of a table the migration
// alters, which the first lock's LOCK TABLE takes with their parent, since it names no ONLY; the
// table behind an index it drops or alters, which no statement of it names; the table a dropped
// table's foreign key references, which DROP TABLE locks ACCESS EXCLUSIVE as it drops the key; a
// table the migration creates and indexes, which no autovacuum can hold before the migration runs;
// and the tables a migration only writes rows to or checks rows against (ROW EXCLUSIVE and ROW
// SHARE), which the first lock leaves out on purpose. The parents fixture seeds rows, since on an
// empty table a foreign key locks nothing: child and follower take ROW EXCLUSIVE from a deleted
// parent row (a cascade and a set null), grandchild the cascade from child's row, and watcher ROW
// SHARE, the check that no row of it still references that parent; each row child gains or changes
// is checked against parent, ROW SHARE on parent.
func TestTheFirstLockAuditAcceptsWhatTheFirstLockTakes(t *testing.T) {
	t.Parallel()
	const things = "create table things (id integer, kind text); create index things_kind on things (kind)"
	const parents = `create table parent (id integer primary key);
		create table child (id integer primary key, parent_id integer references parent on delete cascade);
		create table grandchild (id integer primary key, child_id integer references child on delete cascade);
		create table watcher (id integer primary key, parent_id integer references parent);
		create table follower (id integer primary key, parent_id integer references parent on delete set null);
		insert into parent values (1), (2);
		insert into child values (1, 1);
		insert into grandchild values (1, 1);
		insert into follower values (1, 1);`
	for name, tc := range map[string]struct{ first, second string }{
		"a table the migration alters": {
			first:  things,
			second: "alter table things add column note text",
		},
		"a table whose policy the migration makes": {
			first:  things,
			second: "create policy things_visible on things using (true)",
		},
		"a partition of the table the migration alters": {
			first:  "create table parts (id integer, kind text) partition by list (kind); create table parts_a partition of parts for values in ('a')",
			second: "alter table parts add column note text",
		},
		"an inheritance child of the table the migration alters": {
			first:  "create table things (id integer, kind text); create table kid () inherits (things)",
			second: "alter table things add column note text",
		},
		"an index the migration drops": {
			first:  things,
			second: "drop index things_kind",
		},
		"an index the migration alters": {
			first:  things,
			second: "alter index things_kind set (fillfactor = 70)",
		},
		"the table a dropped table's foreign key references": {
			first:  parents,
			second: "drop table grandchild",
		},
		"a table the migration creates and indexes": {
			first:  things,
			second: "create table others (id integer); create index others_id on others (id)",
		},
		"the tables a deleted row's foreign keys reach": {
			first:  parents,
			second: "delete from parent where id = 1",
		},
		"the table an inserted or updated row's foreign key checks": {
			first:  parents,
			second: "update child set parent_id = 2; insert into child values (2, 1)",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := auditTwoMigrations(t, tc.first, tc.second); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// auditTwoMigrations runs the first-lock audit over a set of first and second on a database of its
// own.
func auditTwoMigrations(t *testing.T, first, second string) error {
	t.Helper()
	ctx := context.Background()
	conn := connectForTest(t, ctx, openEmptyTestStore(t))
	set := fstest.MapFS{
		"migrations/0001_first.up.sql":  {Data: []byte(first)},
		"migrations/0002_second.up.sql": {Data: []byte(second)},
	}
	return pgmigratetest.CheckFirstLocksAgainstLocks(ctx, conn, set, "migrations")
}

// A migration's stored code can point the search_path at another schema for the rest of the
// migration's transaction, as a column default that calls set_config(…, true) does, and the
// runner inserts the migration's version in that transaction, after the migration's statements.
// The schema other_1792 holds a schema_migrations table of its own, of the same shape, so an
// insert that resolved the name under that search_path would record the version there, where
// the runner's next check does not read it. Exec pins the transaction again after
// the migration's statements (pgmigrate.Pin), so the version lands in public.schema_migrations and
// other_1792.schema_migrations stays empty. The value that sp_local's row holds is the control:
// the default ran, and set_config gave the search_path the value it returned.
func TestMigrateRecordsTheVersionUnderTheValuesResetGives(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	set := fstest.MapFS{
		"migrations/0001_other_versions.up.sql": {Data: []byte(`create schema other_1792;
			create table other_1792.schema_migrations (version bigint primary key, applied_at timestamptz not null default now());
			create table sp_local (id int, sp text default set_config('search_path', 'other_1792, public', true));`)},
		"migrations/0002_sp_local.up.sql": {Data: []byte("insert into sp_local (id) values (1)")},
	}
	if err := store.migrate(ctx, set); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	var searchPath string
	if err := store.Pool.QueryRow(ctx, "select sp from public.sp_local").Scan(&searchPath); err != nil || searchPath != "other_1792, public" {
		t.Fatalf("sp_local holds %q, %v; want \"other_1792, public\": the default that moves the search_path did not run, so the row proves nothing", searchPath, err)
	}
	versions := func(table string) []int {
		t.Helper()
		rows, err := store.Pool.Query(ctx, "select version from "+table+" order by version")
		if err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		recorded, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		return recorded
	}
	if got := versions("public.schema_migrations"); !reflect.DeepEqual(got, []int{1, 2}) {
		t.Errorf("public.schema_migrations holds %v, want [1 2]", got)
	}
	if got := versions("other_1792.schema_migrations"); len(got) != 0 {
		t.Errorf("other_1792.schema_migrations holds %v, want none: the runner recorded a version under the search_path that the migration's stored code set", got)
	}
}

// openIsolatedStoreWithPool opens an empty database of its own and a pool to it (storeWithPool).
func openIsolatedStoreWithPool(t *testing.T, configure func(*pgxpool.Config)) *Store {
	t.Helper()
	admin := adminDatabaseURL(t)
	return storeWithPool(t, testdb.DatabaseOn(t, admin.String(), "", "dispatch_test"), configure)
}

// openTestStoreWithPool is openTestStore on a pool built as openIsolatedStoreWithPool builds its
// own (storeWithPool): a copy of the newest template, for a test that needs the newest schema on a
// pool whose config it sets (a tracer of its own) and whose subject is not the runner. On an empty
// database such a test would apply the whole history again through Migrate for setup alone.
func openTestStoreWithPool(t *testing.T, configure func(*pgxpool.Config)) *Store {
	t.Helper()
	admin := adminDatabaseURL(t)
	template := migratedTemplates.template(t, admin, latestVersion)
	databaseURL := copyOfTemplate(t, admin, template)
	if withoutOwableIndexes {
		checked, err := Open(context.Background(), databaseURL)
		if err != nil {
			t.Fatalf("open the copy of %s: %v", template, err)
		}
		func() {
			defer checked.Pool.Close()
			requireNoOwableIndexStands(t, checked, template)
		}()
	}
	return storeWithPool(t, databaseURL, configure)
}

// storeWithPool is a store on databaseURL whose pool is built as the shared pool is (PoolConfig),
// so a test can hold every connection the pool can give and read each one. configure is given the
// pool's config before it opens, for the size a test needs (MaxConns) or a tracer of its own.
func storeWithPool(t *testing.T, databaseURL string, configure func(*pgxpool.Config)) *Store {
	t.Helper()
	config, err := PoolConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse the isolated database's URL: %v", err)
	}
	config.ConnConfig.RuntimeParams[idleTransactionSetting] = "0"
	configure(config)
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the isolated pool: %v", err)
	}
	store := withTestDeadline(t, &Store{Pool: NewPool(pool)})
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the isolated pool and its separate pools to come back, so they close", store.Pool.Close)
	})
	return store
}

// poolOf is openIsolatedStoreWithPool's configure for a pool of that many connections.
func poolOf(maxConns int32) func(*pgxpool.Config) {
	return func(config *pgxpool.Config) { config.MaxConns = maxConns }
}

// appliedCheck is the statement a runner sends once for each migration it judges on its way to
// applying it (pgmigrate.RecheckRecorded, through applyMigrationOnce or
// applyNonTransactionalMigration), and its only sender outside the tests. The runner sends it with
// pgx.QueryExecModeExec, so no connection's statement cache holds it. Its text must match
// pgmigrate's byte for byte: TestABootJudgesOnlyTheMigrationsItsPrepareDidNotReadAsRecorded counts
// it by its text.
const appliedCheck = `select name, checksum, applied_checksum from "schema_migrations" where version = $1::bigint`

// connectForTest opens one connection of its own to store's database, closed when t ends.
func connectForTest(t *testing.T, ctx context.Context, store *Store) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect to the test database: %v", err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

// rowsReadOf answers how many rows of table the transaction tx has read so far, by a scan of the
// table or fetched through an index: pg_stat_xact_user_tables counts a transaction's own reads
// before any flush.
func rowsReadOf(t testing.TB, ctx context.Context, tx pgx.Tx, table string) (read int64) {
	t.Helper()
	if err := tx.QueryRow(ctx, `select coalesce(seq_tup_read, 0) + coalesce(idx_tup_fetch, 0)
		from pg_stat_xact_user_tables where relid = to_regclass('public.' || $1)`, table).Scan(&read); err != nil {
		t.Fatalf("read how many rows of %s the transaction has read: %v", table, err)
	}
	return read
}

// A migration whose own text runs a session SET - one without LOCAL - leaves that setting on the
// connection it ran on. The runner resets each connection it used before it goes back to the pool
// (pgmigrate.ResetSession through unlockSessionKey), so no connection the pool can give carries the
// migration's statement_timeout or search_path after migrate returns. The test holds every
// connection the pool can give and reads each, since the pool may hold several and the migration
// ran on one of them. The control runs the same SET in a committed transaction on a connection of
// its own and reads it back, which shows the SET is a session SET that survives a commit, so the
// row proves the reset did the clearing.
//
// Control: remove pgmigrate.ResetSession from resetLent and this fails, a pooled connection reading
// 77s and the leak schema.
func TestMigrateResetsSessionSettingsAMigrationLeftOnThePooledConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const poolSize = 4
	store := openIsolatedStoreWithPool(t, poolOf(poolSize))
	schema := "leak_" + randomDatabaseSuffix(t)
	set := fstest.MapFS{
		"migrations/0001_schema.up.sql": {Data: []byte("create schema " + schema)},
		"migrations/0002_leak.up.sql":   {Data: []byte("set statement_timeout = '77s'; set search_path = " + schema + ", public")},
	}
	if err := store.migrate(ctx, set); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	// The values a fresh connection reads are the reset values every pooled connection must show.
	fresh := connectForTest(t, ctx, store)
	var wantTimeout, wantSearchPath string
	if err := fresh.QueryRow(ctx, "select current_setting('statement_timeout'), current_setting('search_path')").Scan(&wantTimeout, &wantSearchPath); err != nil {
		t.Fatalf("read a fresh connection's settings: %v", err)
	}
	if wantTimeout == "77s" || strings.Contains(wantSearchPath, schema) {
		t.Fatalf("a fresh connection already reads the leaked settings (%q, %q); the row proves nothing", wantTimeout, wantSearchPath)
	}

	var held []*pgxpool.Conn
	for i := range poolSize {
		conn, err := store.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire pooled connection %d: %v", i, err)
		}
		held = append(held, conn)
	}
	for _, conn := range held {
		var timeout, searchPath string
		if err := conn.QueryRow(ctx, "select current_setting('statement_timeout'), current_setting('search_path')").Scan(&timeout, &searchPath); err != nil {
			t.Fatalf("read a pooled connection's settings: %v", err)
		}
		if timeout != wantTimeout || searchPath != wantSearchPath {
			t.Errorf("a pooled connection reads statement_timeout %q and search_path %q; want %q and %q, the reset values: the migration's session SET leaked", timeout, searchPath, wantTimeout, wantSearchPath)
		}
	}
	for _, conn := range held {
		conn.Release()
	}

	control := connectForTest(t, ctx, store)
	if _, err := control.Exec(ctx, "begin; set statement_timeout = '77s'; set search_path = "+schema+", public; commit"); err != nil {
		t.Fatalf("control: run the SET in a committed transaction: %v", err)
	}
	var controlTimeout, controlSearchPath string
	if err := control.QueryRow(ctx, "select current_setting('statement_timeout'), current_setting('search_path')").Scan(&controlTimeout, &controlSearchPath); err != nil {
		t.Fatalf("control: read the settings: %v", err)
	}
	if controlTimeout != "77s" || controlSearchPath != schema+", public" {
		t.Fatalf("control: after a committed SET the connection reads %q and %q; want 77s and %q: the SET does not survive a commit, so the row proves nothing", controlTimeout, controlSearchPath, schema+", public")
	}
}

// The runner resets each connection it used before giving it back to the pool
// (pgmigrate.ResetSession). The reset runs DISCARD ALL and then pgx's DeallocateAll. DISCARD ALL
// deallocates the server's prepared statements, and DeallocateAll clears pgx's own cache of them,
// so the next parameterized query on that connection prepares again rather than naming a statement
// the server dropped. The runner still sends some statements in pgx's cache mode on a pooled
// connection that holds its key: Pin's set_config, its prepare's read of the version table's
// columns, and the unlock (keyUnlock), which runs last before the reset, so every connection
// the runner used held the unlock in its cache when the reset ran. The try for the key, the
// recheck's reads of the version table and the record go with pgx.QueryExecModeExec and are cached
// nowhere. After migrate the unlock's own text succeeds on every connection the pool can give.
//
// Control: remove the DeallocateAll call from pgmigrate.ResetSession, keeping DISCARD ALL, and this
// fails with SQLSTATE 26000 ("prepared statement ... does not exist"): migrate itself fails at the
// first cached statement it sends on a connection after its reset, Pin's set_config at the first
// migration, which names a server statement that DISCARD ALL dropped while pgx's cache still holds
// it. A connection whose reset left the cache so and that the run did not use again fails the
// unlock below the same way.
func TestMigrateClearsThePgxStatementCacheItReset(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const poolSize = 4
	store := openIsolatedStoreWithPool(t, poolOf(poolSize))
	set := fstest.MapFS{
		"migrations/0001_a.up.sql": {Data: []byte("create table a (id int)")},
		"migrations/0002_b.up.sql": {Data: []byte("create table b (id int)")},
		"migrations/0003_c.up.sql": {Data: []byte("create table c (id int)")},
		"migrations/0004_d.up.sql": {Data: []byte("create table d (id int)")},
	}
	if err := store.migrate(ctx, set); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// The runner sent keyUnlock in pgx's cache mode on each connection it held the key on,
	// last before that connection's reset, so pgx held it in that connection's statement cache
	// until the reset cleared it.
	var held []*pgxpool.Conn
	for i := range poolSize {
		conn, err := store.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire pooled connection %d: %v", i, err)
		}
		held = append(held, conn)
	}
	for _, conn := range held {
		// No connection holds the key now, so the unlock answers false, which says nothing here.
		var freed bool
		if err := conn.QueryRow(ctx, keyUnlock, migrationLockKey).Scan(&freed); err != nil {
			t.Errorf("the unlock the runner sent in pgx's cache mode failed on a connection it reset: %v", err)
		}
	}
	for _, conn := range held {
		conn.Release()
	}
}

// prepareVersionTable pins its transaction (the store's Locking's Pin), so the ALTER TABLE that
// gives an earlier runner's schema_migrations the identity columns, and widens an integer version,
// waits for its ACCESS EXCLUSIVE lock within the store's lock_timeout, and tries it again after a
// timeout, pausing on the store's clock in between, as a migration is tried
// (pgmigrate.Locking.RetryVersionTableLockTimeouts). Here another connection holds ACCESS SHARE on
// such a table in an open transaction, so the alter must wait for it. A holder that stays gives
// every attempt up at the lock_timeout, and the boot fails with a lock-timeout error (SQLSTATE
// 55P03) once the store's retry budget has run out, here after three of them (the store retries
// under threeAttempts), rather than waiting without limit; a holder that ends after the first
// attempt, as a pg_dump does, lets the next attempt through, and the boot goes on. The first two
// rows are tables an earlier runner left: an integer version from before the timestamps, under a
// set that holds one, which the alter widens and gives the columns; and a bigint version, which
// it gives the columns alone.
//
// The store runs under production's Timeout, 5 s, on a fake clock. Under a shorter Timeout an
// alter that gives up sooner passes - one under a shorter lock_timeout set after the pin, one
// that locks NOWAIT, or one bounded by anything else short of 5 s - and no assertion that ends
// sooner fails on each of those. So each row waits out the 5 s of each attempt that times out.
// Read on the database's clock from the moment pg_locks gives as the
// start of the first attempt's wait for the holder's lock (lockWaitBegan) to prepareVersionTable's
// return (waitedSince), prepareVersionTable returns, where the holder stays, no sooner than every
// attempt's 5 s after that wait began, which each of those fails, and no later than 5 s past them,
// which a longer bound fails; where the holder ends after the first attempt, it returns no sooner
// than that attempt's 5 s. The wall clock from the call would not do: it also counts what the
// runner does before that wait begins, so a slow start lets a shorter wait pass. The pauses
// between attempts run on the store's clock and take no wall time. The test holds the lock until
// it has read the outcome, and each give-up is a fact the runner reports: the pause it arms on the
// store's clock once an attempt has timed out (awaitThePause), which the test then moves past, and
// the 55P03 it returns after the last.
//
// Control: remove the Pin call from prepareVersionTable's callback and the alter waits without
// limit: the wait for the runner's first pause gives up at the test binary's deadline less
// testwait's margin, naming it. Remove the retry, and the third row fails on the first attempt's
// timeout, and the first two find no pause armed.
//
//nolint:paralleltest // it holds prepareVersionTable's give-up to a bound on the database's clock, every attempt's lock_timeout and 5 s more, which the package's tests beside it could stretch; its three rows, each idle in a lock wait, run beside each other.
func TestMigratePrepareVersionTableBoundsItsAlterLock(t *testing.T) {
	attempts := time.Duration(threeAttemptCount)
	// Every attempt waits out the lock timeout, which the server counts from the moment that
	// attempt's wait began; the pauses between them run on the store's fake clock.
	bound := attempts * pgmigrate.LockTimeout
	for name, tc := range map[string]struct {
		versionType string
		set         []pgmigrate.Migration
		release     bool
	}{
		"widen and add the identity columns":         {"integer", []pgmigrate.Migration{{Version: 20261030120000, Name: "20261030120000_stamped.up.sql"}}, false},
		"add the identity columns":                   {"bigint", nil, false},
		"a holder that ends after the first attempt": {"bigint", nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store := openIsolatedStoreWithPool(t, poolOf(4))
			store.locking.RetryBudget = threeAttempts
			fake := underLocking(store, 0)
			if _, err := store.Pool.Exec(ctx, "create table schema_migrations (version "+tc.versionType+" primary key, applied_at timestamptz not null default now())"); err != nil {
				t.Fatalf("seed an earlier runner's schema_migrations: %v", err)
			}
			holder := connectForTest(t, ctx, store)
			if _, err := holder.Exec(ctx, "begin; lock table schema_migrations in access share mode"); err != nil {
				t.Fatalf("hold a lock on schema_migrations: %v", err)
			}
			t.Cleanup(func() { _, _ = holder.Exec(context.Background(), "rollback") })

			prepared := make(chan error, 1)
			go func() {
				_, err := store.prepareVersionTable(ctx, tc.set)
				prepared <- err
			}()
			// The first attempt's wait for the holder's lock, which the runner's pause after it, or
			// prepareVersionTable's return, says is over.
			pause := fake.Now().Add(retryPause(1))
			began := lockWaitBegan(t, store, "relation", func() bool { return len(prepared) > 0 || slices.ContainsFunc(fake.Armed(), pause.Equal) })
			if tc.release {
				// The first attempt gave up on the holder's lock, and the runner holds nothing while
				// it pauses: the holder ends there, as a pg_dump that finishes does, and the runner
				// tries again.
				awaitThePause(t, fake, 1)
				if _, err := holder.Exec(ctx, "rollback"); err != nil {
					t.Fatalf("end the holder: %v", err)
				}
				fake.Advance(retryPause(1))
				err := testwait.Receive(t, "prepareVersionTable to return once the holder ended", prepared)
				waited := waitedSince(t, store, began)
				if err != nil {
					t.Fatalf("prepareVersionTable returned %v %v after its first wait for the lock began, on the database's clock; want the attempt after the holder ended to go through", err, waited)
				}
				if waited < pgmigrate.LockTimeout {
					t.Errorf("prepareVersionTable returned %v after its first wait for the lock began, on the database's clock; want it to have waited out the first attempt (%v)", waited, pgmigrate.LockTimeout)
				}
				return
			}
			movePastEveryPause(t, fake)
			err := testwait.Receive(t, "prepareVersionTable to give up after its last attempt", prepared)
			waited := waitedSince(t, store, began)
			if !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) || !strings.Contains(err.Error(), fmt.Sprintf("after %d attempts", threeAttemptCount)) {
				t.Fatalf("prepareVersionTable returned %v %v after its first wait for the lock began, on the database's clock; want a lock-timeout error (SQLSTATE %s) after %d attempts: the alter was not bounded", err, waited, pgerrcode.LockNotAvailable, threeAttemptCount)
			}
			if pgmigrate.IsRefusal(err) {
				t.Errorf("prepareVersionTable = %v; a lock timeout reads as a refusal of the recorded rows", err)
			}
			if waited < bound || waited > bound+5*time.Second {
				t.Errorf("prepareVersionTable returned %v after its first wait for the lock began, on the database's clock; want about %v, every attempt's LockTimeout (the pauses between them run on the store's clock)", waited, bound)
			}
		})
	}
}

// assertRecordsEveryVersion checks that schema_migrations holds exactly the versions of the
// embedded set.
func assertRecordsEveryVersion(t *testing.T, store *Store) {
	t.Helper()
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	recorded := recordedVersions(t, store)
	want := pgmigrate.CoveredWithoutFile(migrations)
	for _, migration := range migrations {
		want = append(want, migration.Version)
	}
	slices.Sort(want)
	if !slices.Equal(recorded, want) {
		t.Errorf("recorded versions = %v, want every embedded version and every version that the baseline covers, %v", recorded, want)
	}
}

// recordedVersions is every version schema_migrations records, in order.
func recordedVersions(t *testing.T, store *Store) []int {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), "select version from schema_migrations order by version")
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	return versions
}

func assertDatabaseObjects(t *testing.T, ctx context.Context, pool *Pool, query string, expected []string) {
	t.Helper()
	rows, err := pool.Query(ctx, query)
	if err != nil {
		t.Fatalf("list database objects: %v", err)
	}
	defer rows.Close()
	objects := map[string]bool{}
	for rows.Next() {
		var object string
		if err := rows.Scan(&object); err != nil {
			t.Fatalf("scan database object: %v", err)
		}
		objects[object] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate database objects: %v", err)
	}
	for _, object := range expected {
		if !objects[object] {
			t.Errorf("migration did not create %s", object)
		}
	}
}

func assertDatabaseObjectsAbsent(t *testing.T, ctx context.Context, pool *Pool, query string, unexpected []string) {
	t.Helper()
	rows, err := pool.Query(ctx, query)
	if err != nil {
		t.Fatalf("list database objects: %v", err)
	}
	defer rows.Close()
	objects := map[string]bool{}
	for rows.Next() {
		var object string
		if err := rows.Scan(&object); err != nil {
			t.Fatalf("scan database object: %v", err)
		}
		objects[object] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate database objects: %v", err)
	}
	for _, object := range unexpected {
		if objects[object] {
			t.Errorf("migration left obsolete %s", object)
		}
	}
}

// migrateThrough applies every migration of the shipped set numbered up to maxVersion that the
// database has not recorded.
func migrateThrough(t *testing.T, store *Store, maxVersion int) {
	t.Helper()
	migrateAbove(t, store, 0, maxVersion)
}

// migrateAbove applies, in order, the migrations of the shipped set numbered above after and up
// to maxVersion, on a database the shipped migrations up to after have already been applied to
// (applyAbove).
func migrateAbove(t *testing.T, store *Store, after, maxVersion int) {
	t.Helper()
	applyAbove(t, store, shippedMigrations(t), after, maxVersion)
}

func (s *Store) prepareVersionTable(ctx context.Context, migrations []pgmigrate.Migration) (map[int]bool, error) {
	return s.prepareVersionTableWith(ctx, s.locking, migrations)
}

func (s *Store) applyMigration(ctx context.Context, migrations []pgmigrate.Migration, migration pgmigrate.Migration) error {
	_, err := s.applyMigrationWith(ctx, s.locking, migrations, migration, nil, true)
	return err
}

func applyAbove(t *testing.T, store *Store, migrations []pgmigrate.Migration, after, maxVersion int) {
	t.Helper()
	if err := applyAboveWith(context.Background(), store, migrations, after, maxVersion, (*Store).applyMigration); err != nil {
		t.Fatal(err)
	}
}

func applyAboveWith(ctx context.Context, store *Store, migrations []pgmigrate.Migration, after, maxVersion int, apply func(*Store, context.Context, []pgmigrate.Migration, pgmigrate.Migration) error) error {
	// The runner's own table (prepareVersionTable), bigint and identity columns included: a test
	// that created the table as an integer would make the runner widen it, which is not what these
	// tests are about.
	recorded, err := store.prepareVersionTable(ctx, migrations)
	if err != nil {
		return fmt.Errorf("prepare schema migrations table: %w", err)
	}
	for _, migration := range migrations {
		if migration.Version <= after || recorded[migration.Version] {
			continue
		}
		if migration.Version > maxVersion {
			break
		}
		if migration.Version == facts.DeliveryStateOnlyVersion {
			if err := facts.CopyDeliveryState(ctx, store.Pool); err != nil {
				return fmt.Errorf("copy the delivery state of the older events: %w", err)
			}
		}
		if err := apply(store, ctx, migrations, migration); err != nil {
			return fmt.Errorf("apply %s: %w", migration.Name, err)
		}
	}
	return nil
}

var shipped struct {
	once       sync.Once
	migrations []pgmigrate.Migration
	err        error
}

func shippedMigrations(t testing.TB) []pgmigrate.Migration {
	t.Helper()
	shipped.once.Do(func() { shipped.migrations, shipped.err = pgmigrate.LoadBuilt(migrationFiles, "migrations") })
	if shipped.err != nil {
		t.Fatalf("load migrations: %v", shipped.err)
	}
	return shipped.migrations
}

func newestBaseline(t testing.TB, migrations []pgmigrate.Migration) pgmigrate.Migration {
	t.Helper()
	newest, ok := pgmigrate.NewestBaseline(migrations)
	if !ok {
		t.Fatal("the set holds no baseline")
	}
	return newest
}

// latestVersion stands for every migration of the shipped set: openMigratedTestStore(t,
// latestVersion) is a database Migrate has brought up to date.
const latestVersion = math.MaxInt

type templateLadder struct {
	useBaseline bool
	migrations  func(t *testing.T) []pgmigrate.Migration
	// head answers the template of latestVersion where the ladder does not build it.
	head func(t *testing.T) string
	// migrateHead brings the ladder's own template of latestVersion up to date, where head is nil.
	migrateHead  func(ctx context.Context, database *Store) error
	atEach       func(t *testing.T, database *Store)
	apply        func(*Store, context.Context, []pgmigrate.Migration, pgmigrate.Migration) error
	buildContext func() (context.Context, context.CancelFunc, clock.Deadline)
	opened       func(t *testing.T, database *Store)

	mu    sync.Mutex
	rungs map[int]*templateRung
	// made names every template database the ladder created, published or not, for dropAll.
	made []string
}

// templateRung is a ladder's entry for one version.
type templateRung struct {
	version int
	name    string
	// built is closed when the build of the template ends, whether or not it succeeded.
	built chan struct{}
	// failed says the build ended without publishing the template. It is written under the
	// ladder's mutex before built is closed, so an ask reads it under that mutex or once it has
	// received built's close.
	failed bool
	err    error
}

// newTemplateLadder is a ladder over migrations, which has built nothing yet.
func newTemplateLadder(migrations func(t *testing.T) []pgmigrate.Migration) *templateLadder {
	return &templateLadder{
		migrations:   migrations,
		apply:        (*Store).applyMigration,
		buildContext: templateBuildContext,
		rungs:        map[int]*templateRung{},
	}
}

func templateBuildContext() (context.Context, context.CancelFunc, clock.Deadline) {
	end, bounded := testwait.MainGiveUpAt()
	deadline := pgmigrate.DeadlineForTest(end, bounded)
	if !bounded {
		return context.Background(), func() {}, deadline
	}
	ctx, cancel := context.WithDeadline(context.Background(), end)
	return ctx, cancel, deadline
}

var builtFixtureMigrations = sync.OnceValues(func() ([]pgmigrate.Migration, error) {
	return pgmigrate.LoadBuilt(migrationFiles, "migrations")
})

// migratedTemplates builds historical versions from the shipped migrations. The template of the
// current version is the server's: every test process of the login copies the same one.
var migratedTemplates = func() *templateLadder {
	ladder := newTemplateLadder(func(t *testing.T) []pgmigrate.Migration {
		t.Helper()
		migrations, err := builtFixtureMigrations()
		if err != nil {
			t.Fatalf("load migrations for the test fixtures: %v", err)
		}
		return migrations
	})
	ladder.useBaseline = true
	ladder.head = func(t *testing.T) string {
		t.Helper()
		var form strings.Builder
		for _, index := range SearchIndexes() {
			form.WriteString(index.Statement + "\n")
		}
		return serverTemplate(t, "dispatch_store_v1_", form.String(), migrateHeadTemplate)
	}
	if withoutOwableIndexes {
		ladder.atEach = dropOwableIndexesOfTemplate
	}
	return ladder
}()

// migrateHeadTemplate brings an empty database to the current version with Store.Migrate, whose
// baseline supplies the old schema in one step, and builds the search indexes, as boot does.
func migrateHeadTemplate(databaseURL string) error {
	migrationCtx, cancel, deadline := templateBuildContext()
	defer cancel()
	database, err := Open(context.Background(), databaseURL)
	if err != nil {
		return fmt.Errorf("open the head template: %w", err)
	}
	defer database.Pool.Close()
	database.locking.Deadline = deadline
	return migrateHeadOn(migrationCtx, database)
}

func migrateHeadOn(ctx context.Context, database *Store) error {
	if err := database.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate the head template using the production baseline: %w", err)
	}
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		return fmt.Errorf("build the search indexes on the head template: %w", err)
	}
	return nil
}

func requireNoOwableIndexStands(t *testing.T, database *Store, template string) {
	t.Helper()
	if !withoutOwableIndexes {
		return
	}
	if err := checkNoOwableIndexStands(context.Background(), database); err != nil {
		t.Fatalf("the copy of %s: %v", template, err)
	}
}

// openMigratedTestStore returns a store on a database of the test's own, dropped when the test
// ends, carrying the newest baseline and the other shipped migrations numbered up to version, as a
// clone of a template rather than by applying them again.
func openMigratedTestStore(t *testing.T, version int) *Store {
	t.Helper()
	admin := adminDatabaseURL(t)
	template := migratedTemplates.template(t, admin, version)
	store := openTemplateCopy(t, admin, template)
	requireNoOwableIndexStands(t, store, template)
	return store
}

func execFixture(t *testing.T, ctx context.Context, database *Store, what, sql string, arguments ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, sql, arguments...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func runScript(ctx context.Context, database *Store, script string) error {
	return database.Pool.AcquireFunc(ctx, func(conn *pgxpool.Conn) error {
		_, err := conn.Exec(ctx, script)
		return err
	})
}

func execScript(t *testing.T, ctx context.Context, database *Store, what, script string) {
	t.Helper()
	if err := runScript(ctx, database, script); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// adminDatabaseURL is DISPATCH_TEST_DATABASE_URL with its path set to the postgres database,
// where create database and drop database run, and its connect_timeout set to the test binary's
// deadline less testwait's margin (testdb.WithConnectDeadline): so each admin connect of the
// template ladder (execOnAdmin), and each pool a template opens on a URL built from it
// (databaseOn), ends at the shared give-up rather than after pgx's own two minutes or never.
// testdb.DatabaseOn, which makes each copy (copyOfTemplate), bounds the copy's connects the same
// way.
func adminDatabaseURL(t *testing.T) url.URL {
	t.Helper()
	admin, err := url.Parse(testdb.WithConnectDeadline(t, testDatabaseURL(t)))
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatal("the test database URL does not parse")
	}
	admin.Path = "/postgres"
	return *admin
}

func (l *templateLadder) template(t *testing.T, admin url.URL, version int) string {
	t.Helper()
	if version == latestVersion && l.head != nil {
		return l.head(t)
	}
	baseline, fromBaseline := 0, false
	if l.useBaseline && version != latestVersion {
		migrations := l.migrations(t)
		fromBaseline = len(pgmigrate.CoveredWithoutFile(migrations)) > 0
		for _, migration := range slices.Backward(migrations) {
			if !fromBaseline && migration.Version <= version && migration.Baseline != nil {
				baseline, fromBaseline = migration.Version, true
			}
		}
	}
	name := "dispatch_template_" + randomDatabaseSuffix(t)
	l.mu.Lock()
	if rung, ok := l.rungs[version]; ok {
		l.mu.Unlock()
		testwait.Receive(t, fmt.Sprintf("the build of the template migrated through version %d", version), rung.built)
		if rung.failed {
			t.Fatalf("the build of the template migrated through version %d failed in the test that started it", version)
		}
		return rung.name
	}
	rung := &templateRung{version: version, name: name, built: make(chan struct{})}
	l.rungs[version] = rung
	var base *templateRung
	for _, other := range l.rungs {
		if other.version >= baseline && other.version < version && !other.failed && (base == nil || other.version > base.version) {
			base = other
		}
	}
	l.mu.Unlock()
	if err := l.build(t, admin, rung, base, fromBaseline); err != nil {
		t.Fatal(err)
	}
	return name
}

// build makes rung's template: once base's build has ended, a file copy of base's template (of an
// empty database when base is nil), moved forward by the set's migrations above base's version up
// to rung's, then closed to connections and published. The deferred publish marks a failed build
// before its caller fails the test, so no ask waiting for it hangs.
func (l *templateLadder) build(t *testing.T, admin url.URL, rung, base *templateRung, useBaseline bool) (err error) {
	t.Helper()
	published := false
	defer func() {
		l.mu.Lock()
		rung.err = err
		l.mu.Unlock()
		l.publish(rung, published)
	}()
	migrationCtx, cancel, deadline := l.buildContext()
	defer cancel()
	from := 0
	statement := "create database " + rung.name + " strategy file_copy"
	if base != nil {
		testwait.Receive(t, fmt.Sprintf("the build of the template migrated through version %d, which the build through version %d starts from", base.version, rung.version), base.built)
		if base.failed {
			return fmt.Errorf("build the template migrated through version %d: the build through version %d, which it starts from, failed", rung.version, base.version)
		}
		from = base.version
		statement = "create database " + rung.name + " template " + base.name + " strategy file_copy"
	}
	if err := execOnAdmin(context.Background(), admin, statement); err != nil {
		return fmt.Errorf("%s: %w", statement, err)
	}
	l.mu.Lock()
	l.made = append(l.made, rung.name)
	l.mu.Unlock()
	if err := execOnAdmin(context.Background(), admin, testdb.WithoutJIT(rung.name)); err != nil {
		return fmt.Errorf("%s: %w", testdb.WithoutJIT(rung.name), err)
	}
	ctx := context.Background()
	database, err := Open(ctx, databaseOn(admin, rung.name))
	if err != nil {
		return fmt.Errorf("open template database %s: %w", rung.name, err)
	}
	database.locking.Deadline = deadline
	// A failed build must release its pool before another test can copy or drop the database.
	defer func() { database.Pool.Close() }()
	if l.opened != nil {
		l.opened(t, database)
	}
	if l.migrateHead != nil && rung.version == latestVersion {
		if err := l.migrateHead(migrationCtx, database); err != nil {
			return err
		}
	} else if base == nil && useBaseline {
		migrations := l.migrations(t)
		if _, err := database.applyPending(migrationCtx, migrations, pgmigratetest.Through(migrations, rung.version)); err != nil {
			return fmt.Errorf("migrate the template through version %d from the baseline: %w", rung.version, err)
		}
		versions := make([]int64, 0, len(migrations))
		applied := make([]string, 0, len(migrations))
		for _, migration := range migrations {
			if migration.Version > rung.version {
				break
			}
			versions = append(versions, int64(migration.Version))
			applied = append(applied, migration.AppliedChecksum())
		}
		if _, err := database.Pool.Exec(migrationCtx, `update schema_migrations m set applied_checksum = f.applied
			from unnest($1::bigint[], $2::text[]) f (version, applied)
			where m.version = f.version and m.applied_checksum is distinct from f.applied`, versions, applied); err != nil {
			return fmt.Errorf("record applied checksums for the template through version %d: %w", rung.version, err)
		}
	} else {
		if err := applyAboveWith(migrationCtx, database, l.migrations(t), from, rung.version, l.apply); err != nil {
			return err
		}
	}
	if l.atEach != nil {
		l.atEach(t, database)
	}
	// Postgres refuses to copy a database a session is connected to, so the template is left
	// with none, and refuses connections from here on so a stray one cannot make a copy fail.
	database.Pool.Close()
	disallow := "alter database " + rung.name + " with allow_connections false"
	if err := execOnAdmin(context.Background(), admin, disallow); err != nil {
		return fmt.Errorf("%s: %w", disallow, err)
	}
	published = true
	return nil
}

// publish ends rung's build: it records whether the build failed, then closes built, which each
// ask waiting for the build receives.
func (l *templateLadder) publish(rung *templateRung, published bool) {
	l.mu.Lock()
	rung.failed = !published
	l.mu.Unlock()
	close(rung.built)
}

// dropAll drops every template database the ladder created, on the server admin names, before
// deadline, and returns an error that names each one it could not drop (dropTemplates).
func (l *templateLadder) dropAll(admin url.URL, deadline time.Time) error {
	l.mu.Lock()
	made := slices.Clone(l.made)
	l.mu.Unlock()
	return dropTemplates(admin, made, deadline)
}

// openTemplateCopy is a store on a copy of template under a name of the test's own,
// dispatch_test_<random> (copyOfTemplate).
func openTemplateCopy(t *testing.T, admin url.URL, template string) *Store {
	t.Helper()
	store, err := Open(context.Background(), copyOfTemplate(t, admin, template))
	if err != nil {
		t.Fatalf("open the copy of %s: %v", template, err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the pool on the copy of "+template+" to come back, so the pool closes", store.Pool.Close)
	})
	store.FileSearch = FileSearchAll
	return withTestDeadline(t, letSitIdle(t, store))
}

// copyOfTemplate creates a copy of template's files with JIT off, drops it when the test ends,
// and returns its URL. testdb.DatabaseOn bounds its connections and cleanup as every test's are.
func copyOfTemplate(t *testing.T, admin url.URL, template string) string {
	t.Helper()
	return testdb.DatabaseOn(t, admin.String(), template, "dispatch_test")
}

// databaseOn is the server admin names with its path set to database.
func databaseOn(admin url.URL, database string) string {
	admin.Path = "/" + database
	return admin.String()
}

// adminExec runs one statement on a connection of its own to the admin database: neither create
// database nor drop database may run in a transaction or against the database it names. A
// failure names the statement, never the URL, which carries a credential.
func adminExec(t testing.TB, admin url.URL, statement string) {
	t.Helper()
	if err := execOnAdmin(context.Background(), admin, statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// execOnAdmin runs statement on a connection of its own to admin, made and used under ctx.
func execOnAdmin(ctx context.Context, admin url.URL, statement string) error {
	conn, err := pgx.Connect(ctx, admin.String())
	if err != nil {
		return fmt.Errorf("connect to the Postgres server at %s: %w", admin.Host, err)
	}
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, statement)
	return err
}

// dropTemplates drops each of names, the templates openMigratedTestStore built, on the server
// admin names, each on a connection of its own made and used before deadline. TestMain gives it
// testdb.TeardownDeadline: go test's alarm stops once m.Run returns, so a drop with no bound of its
// own on a server that stops answering would hold the binary until cmd/go kills it ("ran too
// long"), naming no template. It tries every name, past a failure too, and its error names each
// template it could not drop.
func dropTemplates(admin url.URL, names []string, deadline time.Time) error {
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	var failed []error
	for _, name := range names {
		if err := execOnAdmin(ctx, admin, "drop database if exists "+name+" with (force)"); err != nil {
			failed = append(failed, fmt.Errorf("drop template database %s: %w", name, err))
		}
	}
	return errors.Join(failed...)
}

// storeTestParallelism is how many of this package's tests run at once when the command line names
// no -parallel. Every test calls t.Parallel but those that change or measure something the whole
// process or the server shares (the default logger, a package variable, the process's heap, a
// wall-clock bound), which stay serial and run before the rest. Each parallel test has
// a database of its own and waits on Postgres far more than on a core: alone, the package used 22%
// of 4 CPUs. go test's default of GOMAXPROCS is four on CI's arm runner, but hundreds on a dev box,
// where every test's database and pools would open more connections than the test server allows
// (testlimits.ServerConnections). At eight, envoy-go-race's service peaked at 42 of its 483
// connections (job 137432919111), and a test holds at most about a dozen.
//
// go test parses its flags inside m.Run, so a -parallel on the command line still wins.
const storeTestParallelism = 8

// RunTestsForTest sets the package's default -parallel, compiles libpg_query's WebAssembly module,
// takes its slots of the server's test connection budget (testdb.MainSlots), then runs its tests.
// The module is compiled once for each process, at the first parse, which takes about ten seconds:
// compiled here, it is no part of the time of whichever test parses first. A run that only lists
// the tests (-test.list) parses nothing, so it compiles nothing. It drops every template the
// package's ladder built by testdb.TeardownDeadline counted from the tests' start, failing the run
// on a drop error.
func RunTestsForTest(m *testing.M) int {
	if err := flag.Set("test.parallel", strconv.Itoa(storeTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	if os.Getenv(killedBuildChildEnv) == "" {
		testwait.SkipChildTests("TestASearchIndexBuildInAProcessThatIsKilledChild")
	}
	pgmigratetest.PanicOnZeroDeadlineCuts(testwait.MainGiveUpAt())
	if list := flag.Lookup("test.list"); list == nil || list.Value.String() == "" {
		if _, err := pgparser.ParseToJSON("select 1"); err != nil {
			panic("parse a statement with libpg_query before the tests: " + err.Error())
		}
	}
	if _, ok := testdb.MainSlots(os.Getenv("DISPATCH_TEST_DATABASE_URL"), 0, 0); !ok {
		return 1
	}
	started := time.Now()
	code := testwait.Run(m)
	if admin, err := url.Parse(os.Getenv("DISPATCH_TEST_DATABASE_URL")); err == nil {
		admin.Path = "/postgres"
		// Each template the drop failed on is a line of its own.
		if err := migratedTemplates.dropAll(*admin, testdb.TeardownDeadline(started)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			if code == 0 {
				code = 1
			}
		}
	}
	return code
}

// 0053 pairs an ask's kind with its approval; 0064 adds requested_version to that approval. An
// approval ask carries the fields model.AskApproval decodes and no other kind carries approval,
// not even JSON null. A hand-written row that breaks the pairing either way is refused at insert.
func TestMigrate0053RefusesAnApprovalOnAnyAskButAnApprovalAsk(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	facts.LoadHandWrittenRows(t, store.Pool)
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice@d.example');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-1', 'CORE', 1, 'Spec', '{"kind":"session","id":"s"}', 'U');
	`); err != nil {
		t.Fatalf("seed issue: %v", err)
	}
	const approval = `{"artifact_id":"7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b","name":"spec.md","version":1,"requested_version":1}`
	for _, row := range []struct {
		name     string
		kind     string
		approval *string
		refused  bool
	}{
		{"an approval ask naming no document", "approval", nil, true},
		// The JSON value null is what encoding a nil *model.AskApproval writes (encodeJSON, as the
		// approval-request route writes the column), and it names no document either: asks.Scan
		// reads it as an approval with no artifact, and answering the ask fails on it.
		{"an approval ask whose approval is the JSON null", "approval", new("null"), true},
		// What asks.Scan reads the JSON null as. It separates this check from one that asks only for
		// an object.
		{"an approval ask whose document id is empty, as the JSON null reads back", "approval", new(`{"artifact_id":"","name":"","version":0}`), true},
		// An id that is not a uuid fails the cast answering the ask makes on it (22P02), and one in
		// capitals is never found by asks.OpenRequest, which compares the id as text with the
		// lowercase text Postgres writes, so a new version would never move the ask.
		{"an approval ask whose document id is empty at a real version", "approval", new(`{"artifact_id":"","name":"spec.md","version":1}`), true},
		{"an approval ask whose document id is in capitals", "approval", new(`{"artifact_id":"7C1E8A52-3F4B-4D6E-9A0B-1C2D3E4F5A6B","name":"spec.md","version":1}`), true},
		// A character before or after the uuid, or a letter past f in it, also fails that cast, and
		// asks.OpenRequest never finds the ask. Each row is refused only while its anchor, or the
		// pattern's hex class, is as written.
		{"an approval ask whose document id has a digit after the uuid", "approval", new(`{"artifact_id":"7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b0","name":"spec.md","version":1}`), true},
		{"an approval ask whose document id has a digit before the uuid", "approval", new(`{"artifact_id":"07c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b","name":"spec.md","version":1}`), true},
		{"an approval ask whose document id has a letter that is not hex", "approval", new(`{"artifact_id":"7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6g","name":"spec.md","version":1}`), true},
		// A missing key reads as its zero value, which no writer writes. These are the rows a check
		// with its coalesce around one conjunct alone would store, since a CHECK that evaluates to
		// null passes.
		{"an approval ask naming no version", "approval", new(`{"artifact_id":"7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b","name":"spec.md"}`), true},
		{"an approval ask naming no document name", "approval", new(`{"artifact_id":"7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b","version":1}`), true},
		// asks.Scan decodes the approval into model.AskApproval, whose version is an int and whose name
		// is a string, so a number that is no int, or a name that is no string, fails every read of
		// the ask: the ask itself, its issue, the inbox, answering it, and each new version of its
		// document, which reads the one open approval ask on the document to move it.
		{"an approval ask whose version is not a whole number", "approval", new(`{"artifact_id":"7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b","name":"spec.md","version":1.5}`), true},
		{"an approval ask whose version is written with a fraction", "approval", new(`{"artifact_id":"7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b","name":"spec.md","version":1.0}`), true},
		{"an approval ask whose version is past what an int holds", "approval", new(`{"artifact_id":"7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b","name":"spec.md","version":9223372036854775808}`), true},
		{"an approval ask whose name is not a string", "approval", new(`{"artifact_id":"7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b","name":5,"version":1}`), true},
		// jsonb stores 1e30 as a 31-digit integer, which a check on the digits alone has to bound.
		{"an approval ask whose version is 1e30", "approval", new(`{"artifact_id":"7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b","name":"spec.md","version":1e30}`), true},
		// The first version past ten digits, which no integer version reaches; it is refused only
		// while the digit pattern's bound is ten.
		{"an approval ask whose version has eleven digits", "approval", new(`{"artifact_id":"7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b","name":"spec.md","version":10000000000}`), true},
		// The digit pattern matches the text of the string "1" too; only the number test refuses it,
		// and a string does not decode into the int.
		{"an approval ask whose version is a string", "approval", new(`{"artifact_id":"7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b","name":"spec.md","version":"1"}`), true},
		// Version 0 decodes, but no version has that number and the approval-request route never
		// writes it.
		{"an approval ask at version 0", "approval", new(`{"artifact_id":"7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b","name":"spec.md","version":0}`), true},
		{"a question naming a document", "question", new(approval), true},
		// A check keyed on the approval being an object, (kind = 'approval') = (jsonb_typeof(approval)
		// = 'object'), would store this, and asks.Scan would then put an approval on the question.
		{"a question carrying the JSON null", "question", new("null"), true},
		{"an approval ask naming its document", "approval", new(approval), false},
		// The route writes every version a document has, and a check that admitted too few would
		// refuse its own insert. artifact_versions.number is an integer: 10 is the first version
		// with two digits, and 2147483647 the highest it holds.
		{"an approval ask at version 10", "approval", new(`{"artifact_id":"7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b","name":"spec.md","version":10,"requested_version":10}`), false},
		{"an approval ask at the highest version a document can have", "approval", new(`{"artifact_id":"7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b","name":"spec.md","version":2147483647,"requested_version":2147483647}`), false},
		{"a question naming none", "question", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := store.Pool.Exec(ctx, `
				insert into asks (issue_key, author, question, options, kind, approval)
				values ('CORE-1', '{"kind":"session","id":"s"}', 'Approve spec.md (version 1)?',
					'[{"label":"Approve"},{"label":"Request changes"}]', $1, $2::jsonb)
			`, row.kind, row.approval)
			if !row.refused {
				if err != nil {
					t.Fatalf("insert: %v", err)
				}
				return
			}
			state := ReadSQLState(err)
			if !state.Is(pgerrcode.CheckViolation) || state.PgError().ConstraintName != "asks_approval_kind_check" {
				t.Fatalf("insert error = %v, want SQLSTATE %s naming asks_approval_kind_check", err, pgerrcode.CheckViolation)
			}
		})
	}
}

func (s *Store) MigrateThrough(ctx context.Context, version int) error {
	return s.migrateSet(ctx, s.migrationSet, version)
}

func (s *Store) MigrateSet(ctx context.Context, set fs.FS) error {
	return s.migrate(ctx, set)
}

func (s *Store) MigrateSetWithAppliedTexts(ctx context.Context, set fs.FS, applied map[int]string) error {
	return s.migrateSet(ctx, func() ([]pgmigrate.Migration, error) {
		migrations, err := pgmigrate.LoadBuilt(set, "migrations")
		if err != nil {
			return nil, err
		}
		return migrations, pgmigrate.RecordEarlierTexts(migrations, pgmigrate.EarlierTexts{Versions: applied})
	}, math.MaxInt)
}

// MigrateVersions applies the migrations of fsys, or the embedded set where fsys is nil, whose
// versions are listed, or every migration where versions is nil. It answers the versions this
// call recorded, in the order it recorded them, also when it fails part way: a version another
// runner recorded first is not among them.
func (s *Store) MigrateVersions(ctx context.Context, fsys fs.FS, versions []int) ([]int, error) {
	load := embeddedMigrations
	if fsys != nil {
		load = func() ([]pgmigrate.Migration, error) { return directoryMigrations(fsys) }
	}
	migrations, err := s.loadSet(load)
	if err != nil {
		return nil, err
	}
	if versions == nil {
		return s.applyPending(ctx, migrations, func(int) bool { return true })
	}
	requested := make(map[int]bool, len(versions))
	for _, version := range versions {
		requested[version] = false
	}
	for _, migration := range migrations {
		if _, ok := requested[migration.Version]; ok {
			requested[migration.Version] = true
		}
	}
	var unknown []int
	for version, found := range requested {
		if !found {
			unknown = append(unknown, version)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		if fsys == nil {
			return nil, fmt.Errorf("no embedded migration carries these versions: %v (none applied)", unknown)
		}
		return nil, fmt.Errorf("no migration in the supplied set carries these versions: %v (none applied)", unknown)
	}
	return s.applyPending(ctx, migrations, func(version int) bool { return requested[version] })
}

func directoryMigrations(fsys fs.FS) ([]pgmigrate.Migration, error) {
	set, err := pgmigrate.LoadBuilt(fsys, ".")
	if err != nil {
		return nil, err
	}
	return set, pgmigrate.RecordEarlierTexts(set, pgmigrate.EarlierTexts{FirstText: true})
}

func (s *Store) migrate(ctx context.Context, fsys fs.FS) error {
	return s.migrateThrough(ctx, fsys, math.MaxInt)
}

func (s *Store) migrateThrough(ctx context.Context, fsys fs.FS, version int) error {
	return s.migrateSet(ctx, func() ([]pgmigrate.Migration, error) {
		return pgmigrate.LoadBuilt(fsys, "migrations")
	}, version)
}

func (s *Store) migrateSet(ctx context.Context, load func() ([]pgmigrate.Migration, error), version int) error {
	migrations, err := s.loadSet(load)
	if err != nil {
		return err
	}
	if version != math.MaxInt && !slices.ContainsFunc(migrations, func(m pgmigrate.Migration) bool { return m.Version == version }) {
		return fmt.Errorf("migrate through %d: no embedded migration carries that version, none applied", version)
	}
	_, err = s.applyPending(ctx, migrations, pgmigratetest.Through(migrations, version))
	return err
}

func readText(t *testing.T, store *Store, query string) string {
	t.Helper()
	var value *string
	if err := store.Pool.QueryRow(context.Background(), query).Scan(&value); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	if value == nil {
		return "null"
	}
	return *value
}

func tableExists(t *testing.T, store *Store, table string) bool {
	t.Helper()
	var exists bool
	if err := store.Pool.QueryRow(context.Background(), `select to_regclass($1) is not null`, table).Scan(&exists); err != nil {
		t.Fatalf("read whether %s exists: %v", table, err)
	}
	return exists
}

func seedCoreWithADefaultAssignee(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice@d.example')
	`); err != nil {
		t.Fatalf("seed project CORE naming a default assignee: %v", err)
	}
}
