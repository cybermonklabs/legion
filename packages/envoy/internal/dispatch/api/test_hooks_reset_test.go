//go:build testhooks

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// resetHookCommit is the commit every server of these tests is stamped with (Deps.BuildCommit), as
// a dispatchd-test image is: its boot announces it (bootStamped), and its block index keys its
// event cursor on it.
const resetHookCommit = "77060a5e77060a5e77060a5e77060a5e77060a5e"

// resetHookBuild is the dashboard build every booted process of these tests serves.
const resetHookBuild = "reset-hook-build"

// harnessLogins are the people a reset that names none leaves: the browser harness's.
var harnessLogins = []string{"alice", "bob"}

// bootStamped writes on database what a dispatchd-test process stamped with resetHookCommit
// writes as it boots, the rows a reset keeps: its dashboard build (publishBuild, whose insert also
// stamps owner_lock_legacy_mark), its row of the process registry as processes.Register writes it,
// and the fleet's build announcement, which the boot's announcer (startup.Announcer) inserts once
// every live process serves that commit. No server of this package's tests boots itself
// (cmd/dispatch's main does), so the rows are written here, before the server is built on them.
func bootStamped(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	publishBuild(t, database, resetHookBuild, "/assets/index-reset.js")
	if _, err := database.Pool.Exec(ctx, `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, schema_version, schema_creatable, owner_lock_protocol)
		values (gen_random_uuid(), $1, $2, '{fingerprint}', $3, $4, $5)`,
		resetHookCommit, resetHookBuild, pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol); err != nil {
		t.Fatalf("register the booted process: %v", err)
	}
	announcing, stop := context.WithCancel(ctx)
	defer stop()
	announced := make(chan struct{})
	go func() {
		defer close(announced)
		startup.New(startup.Deps{Pool: database.Pool, Commit: resetHookCommit, TupleKinds: refs.TupleKinds}).Run(announcing)
	}()
	testwait.Eventually(t, "the boot's announcement of "+resetHookCommit, func() bool {
		var held bool
		err := database.Pool.QueryRow(ctx,
			`select exists (select 1 from server_build_announcements where commit = $1)`, resetHookCommit).Scan(&held)
		return err == nil && held
	})
	stop()
	testwait.Receive(t, "the announcer's end", announced)
}

// resetRig is a server with the test hooks on, stamped with resetHookCommit, on a database its
// boot wrote (bootStamped), and the server Register mounted, whose test hooks a test sets.
type resetRig struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
	served   *server
}

// newResetRig builds a resetRig from options, on options.store where it names one, else on a
// database of its own.
func newResetRig(t *testing.T, options testServerOptions) resetRig {
	t.Helper()
	options.testHooks = true
	options.buildCommit = resetHookCommit
	if options.store == nil {
		options.store = storetest.Open(t)
	}
	bootStamped(t, options.store)
	handler, database, deps, served := newRegisteredTestServer(t, options)
	return resetRig{handler: handler, database: database, deps: deps, served: served}
}

// postReset is POST /api/v1/_test/reset with body, {} where it is nil, under the deployment's
// shared agent token, as the browser harness sends it.
func postReset(t *testing.T, handler http.Handler, body any) *httptest.ResponseRecorder {
	t.Helper()
	if body == nil {
		body = map[string]any{}
	}
	return bearerRequest(t, handler, http.MethodPost, "/api/v1/_test/reset", body)
}

// sendReset is postReset with the body {}, for a goroutine other than the test's, which may not
// fail the test.
func sendReset(handler http.Handler) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/_test/reset", strings.NewReader("{}"))
	request.Header.Set("Authorization", "Bearer agent-token")
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// requireResetAnsweredOK fails t unless response is the hook's success, 200 {"ok":true}.
func requireResetAnsweredOK(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != `{"ok":true}` {
		t.Fatalf("POST /api/v1/_test/reset: status=%d body=%s, want 200 {\"ok\":true}", response.Code, response.Body.String())
	}
}

// reset closes the server's live documents and waits for their settlements, as the harness does
// before it resets, then resets the database with body, which must answer 200 {"ok":true}.
func (r resetRig) reset(t *testing.T, body any) {
	t.Helper()
	quiesceDocumentRooms(t, r.handler)
	requireResetAnsweredOK(t, postReset(t, r.handler, body))
}

// execEach runs each statement on database, failing t naming the first that fails.
func execEach(t *testing.T, database *store.Store, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// resetFixture is what seedResetFixture wrote: the issue, its spec, and the comment, the ask and
// the message on it.
type resetFixture struct {
	issue, spec, comment, ask, message string
}

// seedResetFixture writes, through the API and through the stores the delivery intake and the
// store's seed write through, rows of the kinds a browser row leaves behind: a project and an issue
// with its spec, a comment, an ask, a message and a project document; the delivery settings, a
// pull request and a deploy run with its job; and a tuple of the node and tuple store beside the
// block schema's (writeProductTuple).
func seedResetFixture(t *testing.T, rig resetRig) resetFixture {
	t.Helper()
	issue := createInteractionIssue(t, rig.handler, "RSET", "What a reset empties", "# Spec\n\nWhat the reset takes.\n")
	comment := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "A remark the reset takes.",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create a comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	fixture := resetFixture{
		issue: issue.Key, spec: issue.PrimaryArtifactID, comment: decodeBody[model.Comment](t, comment).ID,
		ask:     createIssueAsk(t, rig.handler, issue.Key, "Does the reset take this?"),
		message: createIssueMessage(t, rig.handler, issue.Key, map[string]any{"body": "A message the reset takes."}, "alice").ID,
	}
	createProjectDocument(t, rig.handler, "RSET", "Reset notes", "# Notes\n\nWhat the reset takes.\n")
	seedHubSettings(t, rig.database)
	merged := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	upsertPR(t, rig.database, hubPR(7706, merged))
	upsertDeploy(t, rig.database, 7706, merged, merged.Add(10*time.Minute))
	if err := writeProductTuple(context.Background(), rig.database, issue.Key); err != nil {
		t.Fatalf("write a tuple of the issue: %v", err)
	}
	return fixture
}

// writeProductTuple appends, through the store's own writer (graphstore.Write, the write of a seed
// or a backfill), one tuple of the issue key: a row of graph_tuples beside the block schema's, at
// the next seq the sequence hands out. It answers the write's error, so a caller reads a duplicate
// key the write meets.
func writeProductTuple(ctx context.Context, database *store.Store, key string) error {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := graphstore.Write(ctx, tx, nil, []graphstore.Tuple{{
		FromKind: graphstore.KindIssue, FromID: key, Kind: graphstore.TupleAliasOf,
		ToKind: graphstore.KindIssue, ToID: key, At: time.Now().UTC(),
		Who: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent, Asserted: true,
	}}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// resetBaseline is the database a reset must leave, made apart from the server under test: one the
// migrations made (storetest.Open), booted as that server's was (bootStamped), with the harness's
// people as a sign-in leaves them - a person, and a session at generation 0
// (PgSessionStore.EnsureSession) - and the search coverage counts filled, as a fresh boot fills
// them (fillCoverageCounts).
func resetBaseline(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	bootStamped(t, database)
	seedPeople(t, database, harnessLogins...)
	sessions := store.NewPgSessionStore(database.Pool)
	for _, login := range harnessLogins {
		if _, err := sessions.EnsureSession(context.Background(), login); err != nil {
			t.Fatalf("start %s's session: %v", login, err)
		}
	}
	fillCoverageCounts(t, database)
	return database
}

// freshColumnTypes are the column types whose values a migration, a boot, a reset or a fill writes
// afresh on each database - a time now() stamps, a random uuid, a transaction id - which a
// comparison of two databases reads only as whether the column holds a value.
var freshColumnTypes = []string{"timestamp with time zone", "timestamp without time zone", "uuid", "xid", "xid8"}

// tableRows reads every table of public on database: each table's rows as JSON objects of their
// columns, sorted. With reduced set, each column of a freshColumnTypes type is read only as
// whether it holds a value, as a comparison with another database reads it; without, every column
// is read as it stands.
func tableRows(t *testing.T, database *store.Store, reduced bool) map[string][]string {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
		select c.relname::text,
			coalesce(array_agg(a.attname::text order by a.attnum) filter (where format_type(a.atttypid, null) = any($1)), '{}')
		from pg_class c join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')
		group by c.relname`, freshColumnTypes)
	if err != nil {
		t.Fatalf("list the tables of public: %v", err)
	}
	fresh := map[string][]string{}
	for rows.Next() {
		var table string
		var columns []string
		if err := rows.Scan(&table, &columns); err != nil {
			t.Fatalf("list the tables of public: %v", err)
		}
		fresh[table] = columns
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list the tables of public: %v", err)
	}
	tables := map[string][]string{}
	for table, columns := range fresh {
		read, err := database.Pool.Query(ctx, `select to_jsonb(r)::text from public.`+pgx.Identifier{table}.Sanitize()+` r`)
		if err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		texts, err := pgx.CollectRows(read, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		if reduced {
			for index, text := range texts {
				texts[index] = withPresenceOf(t, table, text, columns)
			}
		}
		slices.Sort(texts)
		tables[table] = texts
	}
	return tables
}

// withPresenceOf is the row text with each of columns read as whether it holds a value.
func withPresenceOf(t *testing.T, table, text string, columns []string) string {
	t.Helper()
	if len(columns) == 0 {
		return text
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	row := map[string]any{}
	if err := decoder.Decode(&row); err != nil {
		t.Fatalf("decode a row of %s: %v", table, err)
	}
	for _, column := range columns {
		row[column] = row[column] != nil
	}
	encoded, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("encode a row of %s: %v", table, err)
	}
	return string(encoded)
}

// tableDifferences names each table whose rows differ between got and want, but those of skip:
// a table one side lacks, or the rows each side holds that the other does not, the first few of
// each.
func tableDifferences(got, want map[string][]string, skip ...string) []string {
	var differences []string
	tables := slices.Collect(maps.Keys(got))
	for table := range want {
		if _, held := got[table]; !held {
			tables = append(tables, table)
		}
	}
	slices.Sort(tables)
	for _, table := range tables {
		if slices.Contains(skip, table) {
			continue
		}
		gotRows, inGot := got[table]
		wantRows, inWant := want[table]
		switch {
		case !inGot:
			differences = append(differences, fmt.Sprintf("%s: no such table here, which the other database holds", table))
			continue
		case !inWant:
			differences = append(differences, fmt.Sprintf("%s: a table the other database does not hold", table))
			continue
		}
		if slices.Equal(gotRows, wantRows) {
			continue
		}
		differences = append(differences, fmt.Sprintf("%s: %d rows, want %d; rows only here: %s; rows only wanted: %s",
			table, len(gotRows), len(wantRows), firstRowsNotIn(gotRows, wantRows), firstRowsNotIn(wantRows, gotRows)))
	}
	return differences
}

// firstRowsNotIn names the first three rows of rows that other does not hold.
func firstRowsNotIn(rows, other []string) string {
	var only []string
	for _, row := range rows {
		if !slices.Contains(other, row) {
			only = append(only, row)
		}
	}
	if len(only) > 3 {
		return strings.Join(only[:3], " ") + fmt.Sprintf(" and %d more", len(only)-3)
	}
	if len(only) == 0 {
		return "none"
	}
	return strings.Join(only, " ")
}

// sequenceState is a sequence's last_value and is_called, read from the sequence relation itself
// (pg_sequences has no is_called).
type sequenceState struct {
	Last   int64
	Called bool
}

// next is the value the sequence's next nextval answers, its increment being 1.
func (s sequenceState) next() int64 {
	if s.Called {
		return s.Last + 1
	}
	return s.Last
}

func (s sequenceState) String() string { return fmt.Sprintf("(%d, %t)", s.Last, s.Called) }

// sequenceStates reads every sequence of public on database, by name.
func sequenceStates(t *testing.T, database *store.Store) map[string]sequenceState {
	t.Helper()
	ctx := context.Background()
	read, err := database.Pool.Query(ctx,
		`select relname::text from pg_class where relkind = 'S' and relnamespace = 'public'::regnamespace`)
	if err != nil {
		t.Fatalf("list the sequences of public: %v", err)
	}
	names, err := pgx.CollectRows(read, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the sequences of public: %v", err)
	}
	states := map[string]sequenceState{}
	for _, name := range names {
		var state sequenceState
		if err := database.Pool.QueryRow(ctx,
			`select last_value, is_called from public.`+pgx.Identifier{name}.Sanitize()).Scan(&state.Last, &state.Called); err != nil {
			t.Fatalf("read the sequence %s: %v", name, err)
		}
		states[name] = state
	}
	return states
}

// requireBlockIndexCursorsAtZero fails t unless every row of block_index_event_cursors stands at
// event 0, with no other build seen and no object pass owed, and the server's own build holds one,
// of this build's marking rule: where the reset leaves the cursors, so a block index reads the
// emptied log from its first event.
func requireBlockIndexCursorsAtZero(t *testing.T, database *store.Store) {
	t.Helper()
	var others, own int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) filter (where event_id <> 0 or another_build_seen or object_nodes_owed_at is not null),
			count(*) filter (where build_commit = $1 and event_id = 0 and marking_rule = $2)
		from block_index_event_cursors`, resetHookCommit, refs.BlockIndexMarkingRule).Scan(&others, &own); err != nil {
		t.Fatalf("read the block-index event cursors: %v", err)
	}
	if others != 0 || own != 1 {
		t.Errorf("block_index_event_cursors holds %d rows off event 0 and %d rows of build %s at event 0, want none and one", others, own, resetHookCommit)
	}
}

// keptTables are the tables a reset never empties nor writes: the boot's, and those of live
// processes and of state outside the database.
var keptTables = []string{
	"schema_migrations", "dashboard_builds", "dashboard_assets", "dashboard_build_assets", "server_processes",
	"server_build_announcements", "duty_holds", "parent_status_fix", "owner_lock_legacy_mark", "outbox_kept_expiry_cursor",
}

// The reset puts the database back to what the migrations, the server's boot and the harness's
// people leave, whatever the rows a browser row wrote, and leaves the boot's rows as they stand.
func TestResetHookRestoresMigratedStateAndResetsEventReaders(t *testing.T) {
	t.Parallel()

	// A server booted with a commit stamp writes its build announcement at boot: the row and the
	// seq its identity handed out survive a reset, as do every other boot row, a live holder's
	// lease, the boot fix's record, the owner lock's mark and the outbox's position in its stream.
	t.Run("preserved_boot_tables", func(t *testing.T) {
		t.Parallel()
		rig := newResetRig(t, testServerOptions{})
		execEach(t, rig.database,
			`insert into dashboard_assets (path, content, size, sha256) values ('/assets/index-reset.js', 'x', 1, sha256('x'))`,
			`insert into dashboard_build_assets (build, path) values ('`+resetHookBuild+`', '/assets/index-reset.js')`,
			`insert into duty_holds (name, holder, token, expires_at) values ('reset-hook-lease', gen_random_uuid(), 'held', now() + interval '1 hour')`,
			`insert into parent_status_fix (unlinked, moved) values (2, 3)`,
			`insert into owner_lock_legacy_mark (singleton, seen_at) values (true, now() - interval '1 minute')
				on conflict (singleton) do update set seen_at = excluded.seen_at`,
			`insert into outbox_kept_expiry_cursor (sequence, stream_id) values (42, 'reset-hook-stream')`,
		)
		seedResetFixture(t, rig)
		before := tableRows(t, rig.database, false)
		for _, table := range keptTables {
			if len(before[table]) == 0 {
				t.Fatalf("%s holds no row before the reset, so its keeping proves nothing", table)
			}
		}
		var announced string
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select commit from server_build_announcements where seq = 1`).Scan(&announced); err != nil || announced != resetHookCommit {
			t.Fatalf("the boot's announcement at seq 1 = %q (%v), want %s", announced, err, resetHookCommit)
		}
		announcementSeq := sequenceStates(t, rig.database)["server_build_announcements_seq_seq"]

		rig.reset(t, nil)

		after := tableRows(t, rig.database, false)
		for _, table := range keptTables {
			if !slices.Equal(after[table], before[table]) {
				t.Errorf("%s after the reset:\n%s\nwant it as before:\n%s", table, strings.Join(after[table], "\n"), strings.Join(before[table], "\n"))
			}
		}
		if got := sequenceStates(t, rig.database)["server_build_announcements_seq_seq"]; got != announcementSeq {
			t.Errorf("server_build_announcements' seq identity reads %s after the reset, want %s as before", got, announcementSeq)
		}
	})

	// The served build a row retired, the process rows a row moved to another build, the trigger
	// that holds a document's appends, and the block schema the graph seed changed after it saved
	// the migrated rows, are each put back, and the tables that kept them are gone.
	t.Run("restores_dirty_boot_and_fault_state", func(t *testing.T) {
		t.Parallel()
		rig := newResetRig(t, testServerOptions{})
		ctx := context.Background()
		served := tableRows(t, rig.database, false)
		readSchema := func() []string {
			t.Helper()
			read, err := rig.database.Pool.Query(ctx, `
				select to_jsonb(n)::text from graph_nodes n where kind in ('supertag', 'attribute')
				union all
				select to_jsonb(u)::text from graph_tuples u where from_kind in ('supertag', 'attribute')
				order by 1`)
			if err != nil {
				t.Fatalf("read the block schema's rows: %v", err)
			}
			rows, err := pgx.CollectRows(read, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read the block schema's rows: %v", err)
			}
			return rows
		}
		schema := readSchema()
		execEach(t, rig.database,
			// retireTheServedBuild (e2e/seed.ts).
			`create table e2e_retired_builds as
				select build, entry, first_started_at from dashboard_builds
				where build in (select dashboard_build from server_processes where heartbeat_at > now() - interval '15 seconds')`,
			`update dashboard_builds b set entry = '/assets/index-retired-by-e2e.js', first_started_at = now() - interval '2 hours'
				from e2e_retired_builds kept where b.build = kept.build`,
			// A move of every process to another build, keeping each one's build first.
			`create table e2e_moved_processes as select instance, dashboard_build from server_processes`,
			`update server_processes set dashboard_build = 'build-moved-by-a-row'`,
			// holdTheRoomFor (e2e/failed-room.e2e.ts).
			`create or replace function failed_room_hold() returns trigger language plpgsql as $$
				begin
					perform pg_sleep(60);
					return new;
				end $$`,
			`create trigger failed_room_hold before insert on doc_updates for each row execute function failed_room_hold()`,
			// The graph seed's copies of the migrated block schema, and its changes after them.
			`create table e2e_migrated_schema_nodes as select * from graph_nodes where kind in ('supertag', 'attribute')`,
			`create table e2e_migrated_schema_tuples as select * from graph_tuples where from_kind in ('supertag', 'attribute')`,
			`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
				select kind, 'claim', supertag, visibility, state, attributes, now(), made_by, 0
				from graph_nodes where kind = 'supertag' order by id limit 1`,
			`update graph_nodes set attributes = attributes || '{"changed_by_a_row": true}'
				where kind = 'attribute' and id = (select min(id) from graph_nodes where kind = 'attribute')`,
			`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				values ('supertag', 'claim', 'version', 'value', '99', now(), '{}', 0)`,
			`delete from graph_tuples where seq = (select min(seq) from graph_tuples where from_kind in ('supertag', 'attribute'))`,
		)
		if dirtied := tableRows(t, rig.database, false); slices.Equal(dirtied["dashboard_builds"], served["dashboard_builds"]) ||
			slices.Equal(dirtied["server_processes"], served["server_processes"]) || slices.Equal(readSchema(), schema) {
			t.Fatal("the dirtying left the served build, the process rows or the block schema as they were, so their restore proves nothing")
		}

		rig.reset(t, nil)

		restored := tableRows(t, rig.database, false)
		for _, table := range []string{"dashboard_builds", "server_processes"} {
			if !slices.Equal(restored[table], served[table]) {
				t.Errorf("%s after the reset:\n%s\nwant it as before the row dirtied it:\n%s", table,
					strings.Join(restored[table], "\n"), strings.Join(served[table], "\n"))
			}
		}
		if got := readSchema(); !slices.Equal(got, schema) {
			t.Errorf("the block schema's rows after the reset: %s, want the migrated copy, seq included: %s",
				firstRowsNotIn(got, schema), firstRowsNotIn(schema, got))
		}
		var left []string
		if err := rig.database.Pool.QueryRow(ctx, `
			select array(
				select name from unnest(array['e2e_retired_builds', 'e2e_moved_processes', 'e2e_migrated_schema_nodes', 'e2e_migrated_schema_tuples']) name
				where to_regclass('public.' || name) is not null
				union all
				select 'trigger ' || tgname from pg_trigger where tgname = 'failed_room_hold'
				union all
				select 'function ' || proname from pg_proc where proname = 'failed_room_hold')`).Scan(&left); err != nil {
			t.Fatalf("read what the dirtying left: %v", err)
		}
		if len(left) != 0 {
			t.Errorf("after the reset the database still holds %q, want none of them", left)
		}
	})

	// After a reset of a database a browser row wrote, every table of public holds what the same
	// migrations, the same boot and the harness's people leave on a database of its own, by row
	// count and by every field a migration, a boot or a fill does not stamp afresh (tableRows): the
	// singletons included, search_items_fill done with its completion stamped,
	// suggestion_outcome_cursor at no event and embeddings_rate_limit full. The block-index cursors
	// stand at event 0, this build's among them, where a fresh database holds none yet.
	t.Run("migrated_state_parity", func(t *testing.T) {
		t.Parallel()
		rig := newResetRig(t, testServerOptions{})
		baseline := resetBaseline(t)
		seedResetFixture(t, rig)

		rig.reset(t, nil)

		for _, difference := range tableDifferences(tableRows(t, rig.database, true), tableRows(t, baseline, true), "block_index_event_cursors") {
			t.Error(difference)
		}
		requireBlockIndexCursorsAtZero(t, rig.database)
	})

	// Every sequence of public reads, after the reset, the last_value and is_called the same
	// migrations and boot leave on a database of their own: the sequences the emptied tables own,
	// the two standalone ones no table owns (merge_window_queue_requests,
	// pull_request_link_read_generations), graph_tuples' seq, which the block schema's kept rows
	// hold up, and the boot tables' identity, which the reset leaves.
	t.Run("sequences_restarted", func(t *testing.T) {
		t.Parallel()
		rig := newResetRig(t, testServerOptions{})
		baseline := resetBaseline(t)
		seedResetFixture(t, rig)
		execEach(t, rig.database,
			`select nextval('merge_window_queue_requests'), nextval('merge_window_queue_requests')`,
			`select nextval('pull_request_link_read_generations')`,
		)
		before, want := sequenceStates(t, rig.database), sequenceStates(t, baseline)
		for _, name := range []string{"events_id_seq", "graph_tuples_seq_seq", "merge_window_queue_requests", "pull_request_link_read_generations"} {
			if before[name] == want[name] {
				t.Fatalf("the writes left %s at %s, where a fresh database holds it, so its reset proves nothing", name, before[name])
			}
		}

		rig.reset(t, nil)

		got := sequenceStates(t, rig.database)
		if names, wanted := slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)); !slices.Equal(names, wanted) {
			t.Fatalf("the sequences of public are %q, want the fresh database's %q", names, wanted)
		}
		for _, name := range slices.Sorted(maps.Keys(want)) {
			if got[name] != want[name] {
				t.Errorf("%s reads %s after the reset, want %s as a fresh database holds it (before the reset: %s)", name, got[name], want[name], before[name])
			}
		}
	})

	// The reset leaves each login it names a person with a session at generation 0, as a sign-in
	// leaves one, whatever generation a revocation had moved the login's session to and whoever else
	// had signed in: alice and bob where the request names none. A member the hook does not declare
	// is refused, and nothing is reset.
	t.Run("harness_people_and_gen0_sessions", func(t *testing.T) {
		t.Parallel()
		rig := newResetRig(t, testServerOptions{})
		ctx := context.Background()
		sessions := store.NewPgSessionStore(rig.database.Pool)
		seedPeople(t, rig.database, "carol")
		for _, login := range []string{"alice", "carol"} {
			if _, err := sessions.EnsureSession(ctx, login); err != nil {
				t.Fatalf("start %s's session: %v", login, err)
			}
		}
		if err := sessions.RevokeSessions(ctx, "alice"); err != nil {
			t.Fatalf("revoke alice's sessions: %v", err)
		}
		signedIn := func() (people, held []string) {
			t.Helper()
			if err := rig.database.Pool.QueryRow(ctx, `
				select array(select email from people order by email),
					array(select login || ':' || generation from user_sessions order by login)`).Scan(&people, &held); err != nil {
				t.Fatalf("read the people and their sessions: %v", err)
			}
			return people, held
		}

		rig.reset(t, nil)
		if people, held := signedIn(); !slices.Equal(people, []string{"alice", "bob"}) || !slices.Equal(held, []string{"alice:0", "bob:0"}) {
			t.Errorf("after a reset that names no login: people %q, sessions %q, want [alice bob] and [alice:0 bob:0]", people, held)
		}

		rig.reset(t, map[string]any{"logins": []string{"carol"}})
		if people, held := signedIn(); !slices.Equal(people, []string{"carol"}) || !slices.Equal(held, []string{"carol:0"}) {
			t.Errorf("after a reset that names carol: people %q, sessions %q, want [carol] and [carol:0]", people, held)
		}

		refused := postReset(t, rig.handler, map[string]any{"login": "dave"})
		if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), `"code":"INVALID_JSON"`) {
			t.Errorf("a reset naming a member the hook does not take: status=%d body=%s, want 400 INVALID_JSON", refused.Code, refused.Body.String())
		}
		if people, held := signedIn(); !slices.Equal(people, []string{"carol"}) || !slices.Equal(held, []string{"carol:0"}) {
			t.Errorf("after a refused reset: people %q, sessions %q, want them as the last reset left them", people, held)
		}
	})
}

// A table, a column or a sequence a later migration adds is reset with no change to the reset or
// to the harness: the hook reads them from the catalog.
func TestResetHookCoversAddedAndChangedMigrationTablesWithoutE2EChange(t *testing.T) {
	t.Parallel()

	// A table no foreign key reaches, with a serial key, is emptied, and its sequence restarts, so
	// the next row takes key 1.
	t.Run("added_table", func(t *testing.T) {
		t.Parallel()
		rig := newResetRig(t, testServerOptions{})
		execEach(t, rig.database,
			`create table migration_probe_added (id serial primary key, note text not null)`,
			`insert into migration_probe_added (note) values ('one'), ('two'), ('three')`,
		)

		rig.reset(t, nil)

		var rows int
		var state sequenceState
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select (select count(*) from migration_probe_added), last_value, is_called from migration_probe_added_id_seq`).Scan(&rows, &state.Last, &state.Called); err != nil {
			t.Fatalf("read the added table: %v", err)
		}
		if rows != 0 || state != (sequenceState{Last: 1}) {
			t.Fatalf("the added table holds %d rows and its sequence reads %s after the reset, want 0 rows and (1, false)", rows, state)
		}
		var id int
		if err := rig.database.Pool.QueryRow(context.Background(),
			`insert into migration_probe_added (note) values ('after') returning id`).Scan(&id); err != nil || id != 1 {
			t.Fatalf("the first row after the reset took key %d (%v), want 1", id, err)
		}
	})

	// A column a migration adds to a table the reset already empties: the issues that hold it are
	// emptied, and an issue written after the reset, and a second reset, succeed with the same
	// request.
	t.Run("changed_existing_table", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		execEach(t, database, `alter table issues add column e2e_migration_probe text not null default 'probe'`)
		rig := newResetRig(t, testServerOptions{store: database})
		createInteractionIssue(t, rig.handler, "PROB", "An issue with the added column", "# Spec\n\nProbe.\n")
		execEach(t, rig.database, `update issues set e2e_migration_probe = 'seeded by a row'`)
		count := func() (issues, probed int) {
			t.Helper()
			if err := rig.database.Pool.QueryRow(context.Background(),
				`select count(*), count(*) filter (where e2e_migration_probe is not null) from issues`).Scan(&issues, &probed); err != nil {
				t.Fatalf("count the issues: %v", err)
			}
			return issues, probed
		}
		if issues, probed := count(); issues == 0 || probed != issues {
			t.Fatalf("before the reset: %d issues, %d with the added column, want at least one, each with it", issues, probed)
		}

		rig.reset(t, nil)
		if issues, _ := count(); issues != 0 {
			t.Fatalf("after the reset: %d issues, want none", issues)
		}
		createInteractionIssue(t, rig.handler, "PROB", "An issue after the reset", "# Spec\n\nProbe again.\n")
		rig.reset(t, nil)
		if issues, _ := count(); issues != 0 {
			t.Fatalf("after the second reset: %d issues, want none", issues)
		}
	})

	// A sequence a migration creates that no table owns restarts at its start.
	t.Run("added_standalone_sequence", func(t *testing.T) {
		t.Parallel()
		rig := newResetRig(t, testServerOptions{})
		execEach(t, rig.database,
			`create sequence migration_probe_standalone start with 5`,
			`select nextval('migration_probe_standalone'), nextval('migration_probe_standalone'), nextval('migration_probe_standalone')`,
		)

		rig.reset(t, nil)

		var next int64
		if err := rig.database.Pool.QueryRow(context.Background(), `select nextval('migration_probe_standalone')`).Scan(&next); err != nil || next != 5 {
			t.Fatalf("the added sequence's next value after the reset = %d (%v), want its start, 5", next, err)
		}
	})
}

// triggerAdvancedSequences are the sequences a delete trigger of the reset draws from: a nextval
// is never undone, so after a reset that rolled back each may stand above where it stood.
var triggerAdvancedSequences = []string{
	"delivery_changes_seq_seq", "delivery_changes_pending_id_seq", "search_term_queue_id_seq",
	"search_items_queue_id_seq", "search_coverage_deltas_id_seq",
}

// A reset whose transaction fails right after its sequence statements (the test's fault knob,
// serverHooks.resetFailAfter) answers 500 TEST_HOOK_FAILED and rolls back whole: every row is
// back, and every sequence stands where it stood, graph_tuples' seq among them, but those a delete
// trigger drew from, which stand above it and so reuse no key: delivery_changes' does, since the
// reset's delete of the settings fired its trigger. A tuple written next is stored and the
// settings saved again meet no duplicate key, and a reset without the knob succeeds. The rewind of
// a partly kept table's sequence is a RESTART, which the rollback undoes; the negative control
// rewinds it with setval instead, which no rollback undoes: graph_tuples' seq then stands below the
// rows the rollback brought back, and the next tuple's key is one of theirs, which the store's
// append (on conflict do nothing) drops.
func TestResetHookAbortedAfterTheSequenceRewindKeepsEveryKeyFree(t *testing.T) {
	t.Parallel()
	rig := newResetRig(t, testServerOptions{})
	ctx := context.Background()
	fixture := seedResetFixture(t, rig)
	var above int
	if err := rig.database.Pool.QueryRow(ctx,
		`select count(*) from graph_tuples where from_kind not in ('supertag', 'attribute')`).Scan(&above); err != nil || above == 0 {
		t.Fatalf("graph_tuples holds %d rows beside the block schema's (%v), want some, so the rewind has rows to bring back", above, err)
	}
	quiesceDocumentRooms(t, rig.handler)
	rows, sequences := tableRows(t, rig.database, false), sequenceStates(t, rig.database)

	rig.served.hooks.resetFailAfter.Store(true)
	failed := postReset(t, rig.handler, nil)
	if failed.Code != http.StatusInternalServerError || !strings.Contains(failed.Body.String(), `"code":"TEST_HOOK_FAILED"`) {
		t.Fatalf("a reset failed after its sequence statements answered %d %s, want 500 TEST_HOOK_FAILED", failed.Code, failed.Body.String())
	}

	for _, difference := range tableDifferences(tableRows(t, rig.database, false), rows) {
		t.Errorf("after the failed reset, %s", difference)
	}
	after := sequenceStates(t, rig.database)
	for _, name := range slices.Sorted(maps.Keys(sequences)) {
		was, is := sequences[name], after[name]
		switch {
		case is.next() < was.next():
			t.Errorf("%s reads %s after the failed reset, below %s before it: its next key is one a row holds", name, is, was)
		case slices.Contains(triggerAdvancedSequences, name):
		case is != was:
			t.Errorf("%s reads %s after the failed reset, want %s as before it", name, is, was)
		}
	}
	if was, is := sequences["delivery_changes_seq_seq"], after["delivery_changes_seq_seq"]; is.next() <= was.next() {
		t.Errorf("delivery_changes' seq reads %s after the failed reset, want above %s: the reset's delete of the settings fires its trigger", is, was)
	}

	aliases := func() int {
		t.Helper()
		var count int
		if err := rig.database.Pool.QueryRow(ctx, `
			select count(*) from graph_tuples where from_kind = $1 and from_id = $2 and kind = $3`,
			graphstore.KindIssue, fixture.issue, graphstore.TupleAliasOf).Scan(&count); err != nil {
			t.Fatalf("count the issue's alias tuples: %v", err)
		}
		return count
	}
	written := aliases()
	if err := writeProductTuple(ctx, rig.database, fixture.issue); err != nil {
		t.Errorf("a tuple written after the failed reset: %v", err)
	} else if stored := aliases(); stored != written+1 {
		t.Errorf("a tuple written after the failed reset left the issue %d alias tuples, want %d: the seq it drew is a key a row holds", stored, written+1)
	}
	if _, err := delivery.PutSettings(ctx, rig.database.Pool, delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"release / release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
	}, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Errorf("the delivery settings saved after the failed reset: %v", err)
	}
	rig.served.hooks.resetFailAfter.Store(false)
	rig.reset(t, nil)
}

// statementCapture is a pool tracer that keeps the SQL and the arguments of the first statement
// whose SQL holds marker.
type statementCapture struct {
	marker string
	mu     sync.Mutex
	sql    string
	args   []any
}

func (c *statementCapture) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, c.marker) {
		c.mu.Lock()
		if c.sql == "" {
			c.sql, c.args = data.SQL, data.Args
		}
		c.mu.Unlock()
	}
	return ctx
}

func (*statementCapture) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// resetLockWaits names the locks the reset's backend on database waits for, by the relation each
// is on or its lock type, sorted: none, "", while it waits for no lock.
func resetLockWaits(ctx context.Context, database *store.Store) (string, error) {
	var waits string
	err := database.Pool.QueryRow(ctx, `
		select coalesce(string_agg(coalesce(l.relation::regclass::text, l.locktype), ', ' order by 1), '')
		from pg_stat_activity a join pg_locks l on l.pid = a.pid and not l.granted
		where a.datname = current_database() and a.query like 'DO $reset$%'`).Scan(&waits)
	return waits, err
}

// A delivery settings write that holds delivery_settings before the reset reaches it, and takes
// the delivery change log's lock (6900, 0) in its trigger only once the reset waits for that
// table, and the reset itself, both finish, and neither ends in a deadlock (40P01): the reset takes
// (6900, 0) last in each try of its lock loop, and waits for a held table holding neither it nor
// any table. The writer holds the table in ROW EXCLUSIVE mode, as its upsert takes it, then runs
// delivery.PutSettings's own statement in the same transaction once pg_locks shows the reset
// waiting for delivery_settings and for nothing else. Its settings differ from the ones the
// database holds, so its trigger logs the change (delivery_settings_changed), which is where it
// takes (6900, 0). The negative control takes (6900, 0) before the loop: the reset then holds it
// while it waits for delivery_settings, the writer's trigger waits for it, and one of the two ends
// with 40P01.
func TestResetHookAndADeliverySettingsWriteBothFinish(t *testing.T) {
	t.Parallel()
	rig := newResetRig(t, testServerOptions{})
	ctx := context.Background()
	capture := &statementCapture{marker: "insert into delivery_settings"}
	settings := delivery.DeliverySettings{
		DeployRepo: "acme/gadgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"release / release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
	}
	if _, err := delivery.PutSettings(ctx, storetest.TracedStore(t, rig.database, capture).Pool, settings, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("save the delivery settings once, to read the statement: %v", err)
	}
	if capture.sql == "" {
		t.Fatal("delivery.PutSettings sent no statement inserting into delivery_settings")
	}
	// The fixture's settings (seedHubSettings) replace the captured ones, so the writer's replay of
	// the captured statement below is a change.
	seedResetFixture(t, rig)
	quiesceDocumentRooms(t, rig.handler)

	var logged int64
	if err := rig.database.Pool.QueryRow(ctx, `select coalesce(max(seq), 0) from delivery_changes`).Scan(&logged); err != nil {
		t.Fatalf("read the delivery change log's last seq: %v", err)
	}
	writer, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writer: %v", err)
	}
	defer func() { _ = writer.Rollback(context.Background()) }()
	if _, err := writer.Exec(ctx, `lock table delivery_settings in row exclusive mode`); err != nil {
		t.Fatalf("take delivery_settings in the writer: %v", err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- sendReset(rig.handler) }()
	testwait.Until(t, "the reset to wait for delivery_settings and for nothing else", func() (string, bool) {
		select {
		case response := <-answered:
			t.Fatalf("the reset answered %d %s while the writer held delivery_settings", response.Code, response.Body.String())
		default:
		}
		waits, err := resetLockWaits(ctx, rig.database)
		return waits, err == nil && waits == "delivery_settings"
	})

	if _, err := writer.Exec(ctx, capture.sql, capture.args...); err != nil {
		t.Errorf("the writer's delivery settings write while the reset waits: %v", err)
	} else {
		var changed bool
		if err := writer.QueryRow(ctx, `select exists (select 1 from delivery_changes where kind = 'settings' and seq > $1)`, logged).Scan(&changed); err != nil || !changed {
			t.Errorf("the writer's write logged no settings change (%v), so it never took the change log's lock the test is about", err)
		}
	}
	if err := writer.Commit(ctx); err != nil {
		t.Errorf("the writer's commit: %v", err)
	}
	if response := testwait.Receive(t, "the reset's answer", answered); response.Code != http.StatusOK {
		t.Errorf("the reset answered %d %s, want 200", response.Code, response.Body.String())
	}
}

// resetCountedTables are the tables whose rows a reset that leaves a delete trigger's row behind
// would hold: each table a delete trigger or a deferred constraint trigger writes into.
var resetCountedTables = []string{
	"comment_watermarks", "delivery_changes", "delivery_changes_pending", "search_term_queue", "search_items_queue", "refs_forms_owed",
}

// triggerSourceTables are the tables whose delete fires a trigger that writes a row elsewhere:
// every delivery table that logs its changes, the issue facts and filings, the comments with their
// mentions and deliveries, the references and the four block-reference tables, and the seven
// tables the search coverage counts.
var triggerSourceTables = []string{
	"delivery_pull_requests", "delivery_run_jobs", "delivery_runs", "delivery_session_group_members",
	"delivery_session_groups", "delivery_settings", "issue_facts", "issue_filings", "comments", "comment_mentions",
	"comment_deliveries", "refs", "block_refs", "ask_block_refs", "comment_block_refs", "message_block_refs",
	"artifact_versions", "artifacts", "check_results", "components", "embeddings", "handoffs", "issues",
}

// A reset of a database holding a row in every table whose delete fires a trigger leaves no row
// any trigger wrote: every table but the kept ones holds what the migrations, the boot and the
// harness's people leave (migrated_state_parity's comparison), and each table a delete trigger or a
// deferred constraint trigger writes into is empty. The negative controls: no SET CONSTRAINTS ALL
// IMMEDIATE, whose comment watermarks fire at the commit, after the last delete pass, and leave
// comment_watermarks rows; and a single delete pass, which leaves the rows the delivery tables'
// triggers log into delivery_changes.
func TestResetHookLeavesNoTriggerWrittenRow(t *testing.T) {
	t.Parallel()
	rig := newResetRig(t, testServerOptions{})
	baseline := resetBaseline(t)
	ctx := context.Background()
	fixture := seedResetFixture(t, rig)
	seed := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("seed %s: %v", what, err)
		}
	}
	const alice = `{"kind":"user","id":"alice"}`
	seed("the comment's mention", `insert into comment_mentions (comment_id, target, delivery) values ($1::uuid, 'session:s1', 'btw')`, fixture.comment)
	seed("the comment's delivery", `insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ($1::uuid, 'session:s1', 1, 'btw', 'sent')`, fixture.comment)
	seed("a reference", `insert into refs (from_kind, from_id, to_kind, to_id) values ('issue', $1, 'issue', $1)`, fixture.issue)
	seed("a document block's reference", `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version) values ($1::uuid, 'b1', 'b1', 'issue', $2, 1)`, fixture.spec, fixture.issue)
	seed("an ask block's reference", `insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id) values ($1::uuid, 'b1', 'b1', 'issue', $2)`, fixture.ask, fixture.issue)
	seed("a comment block's reference", `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) values ($1::uuid, 'b1', 'b1', 'issue', $2)`, fixture.comment, fixture.issue)
	seed("a message block's reference", `insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id) values ($1::uuid, 'b1', 'b1', 'issue', $2)`, fixture.message, fixture.issue)
	seed("a check result", `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
		values ($1, $1, $2::uuid, 'b1', 1, 'sha', '', repeat('a', 40), 'pass', $3)`, fixture.issue, fixture.spec, alice)
	seed("a component", `with source as (
			insert into architecture_sources (project_key, repo, branch, installation_id, created_by) values ('RSET', 'acme/widgets', 'main', 1, $1) returning id
		), snapshot as (
			insert into architecture_snapshots (project_key, commit, files) values ('RSET', repeat('b', 40), '[]') returning id
		)
		insert into components (project_key, id, title, prose, snapshot_id, source_id)
		select 'RSET', 'reset-component', 'Reset', 'What the reset takes.', snapshot.id, source.id from source, snapshot`, alice)
	seed("an embedding", `insert into embeddings (kind, id, text_snapshot, content_hash) values ('issue', $1, 'What a reset empties', 'hash') on conflict do nothing`, fixture.issue)
	seed("a handoff", `insert into handoffs (issue_key, phase, version, body, author) values ($1, 'spec', 1, 'Handed on.', $2)`, fixture.issue, alice)
	seed("the issue's facts", `insert into issue_facts (project_key, issue_key) values ('RSET', $1)`, fixture.issue)
	seed("the issue's filing", `insert into issue_filings (issue_key, project_key, filed_at, filer_role, class) values ($1, 'RSET', now(), 'planner', 'out_of_tree')`, fixture.issue)
	seed("a session group and its member", `with grouped as (
			insert into delivery_session_groups (name, created_by, updated_by) values ('Reset group', $1, $1) returning id
		)
		insert into delivery_session_group_members (session_id, group_id) select 's1', id from grouped`, alice)
	var empty []string
	for _, table := range triggerSourceTables {
		var held bool
		if err := rig.database.Pool.QueryRow(ctx, `select exists (select 1 from public.`+pgx.Identifier{table}.Sanitize()+`)`).Scan(&held); err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		if !held {
			empty = append(empty, table)
		}
	}
	if len(empty) != 0 {
		t.Fatalf("the seed left %q empty, so their triggers fire nothing at the reset", empty)
	}

	rig.reset(t, nil)

	got := tableRows(t, rig.database, true)
	for _, difference := range tableDifferences(got, tableRows(t, baseline, true), "block_index_event_cursors") {
		t.Error(difference)
	}
	for _, table := range resetCountedTables {
		if rows := got[table]; len(rows) != 0 {
			t.Errorf("%s holds %d rows after the reset, want none: %s", table, len(rows), firstRowsNotIn(rows, nil))
		}
	}
	requireBlockIndexCursorsAtZero(t, rig.database)
}

// After a reset the coverage routes answer as they do on a server whose database the migrations
// made, booted and filled: the reset empties search_coverage_filled with the rest, and the hook
// fills the counts again before it answers. The negative control is a reset with no fill, after
// which the route answers 503 SEARCH_COVERAGE_NOT_FILLED.
func TestResetHookLeavesSearchCoverageFilled(t *testing.T) {
	t.Parallel()
	rig := newResetRig(t, testServerOptions{})
	fillCoverageCounts(t, rig.database)
	seedSearchCorpus(t, rig.handler)
	windowOwedOwners(t, rig.deps)
	requireEveryKindCovered(t, searchCoverageResponse(t, rig.handler))

	rig.reset(t, nil)

	fresh := newResetRig(t, testServerOptions{})
	fillCoverageCounts(t, fresh.database)
	got := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/search/coverage", nil, "alice")
	want := dispatchRequest(t, fresh.handler, http.MethodGet, "/api/v1/search/coverage", nil, "alice")
	if want.Code != http.StatusOK {
		t.Fatalf("the fresh server's coverage: status=%d body=%s", want.Code, want.Body.String())
	}
	if got.Code != http.StatusOK || !bytes.Equal(got.Body.Bytes(), want.Body.Bytes()) {
		t.Fatalf("coverage after the reset: status=%d body=%s, want 200 and the fresh server's body %s", got.Code, got.Body.String(), want.Body.String())
	}
}

// The hook takes the deployment's shared agent token on a server whose people sign in only with a
// session cookie, as a server with no dev sign-in route serves them: a browser run in the cold
// sign-in mode resets with no person signed in. A request with no credential is refused, as is a
// person named by the tests' header, which such a server does not read.
func TestResetHookAcceptsAgentBearerWithoutDevSignIn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	rig := newResetRig(t, testServerOptions{store: database, identity: identity.CookieIdentity{
		SigningKey: testSigningKey, Sessions: store.NewPgSessionStore(database.Pool),
	}})
	for _, login := range []string{"", "alice"} {
		if refused := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/_test/reset", map[string]any{}, login); refused.Code != http.StatusUnauthorized {
			t.Errorf("a reset with no credential but the header %q: status=%d body=%s, want 401", login, refused.Code, refused.Body.String())
		}
	}
	for _, path := range []string{"/api/v1/_test/reset", "/api/v2/_test/reset"} {
		agent := bearerRequest(t, rig.handler, http.MethodPost, path, map[string]any{})
		if agent.Code != http.StatusOK || strings.TrimSpace(agent.Body.String()) != `{"ok":true}` {
			t.Errorf("POST %s under the shared agent token: status=%d body=%s, want 200 {\"ok\":true}", path, agent.Code, agent.Body.String())
		}
	}
	var people []string
	if err := rig.database.Pool.QueryRow(context.Background(), `select array(select email from people order by email)`).Scan(&people); err != nil || !slices.Equal(people, harnessLogins) {
		t.Errorf("people after the agent's reset = %q (%v), want %q", people, err, harnessLogins)
	}
}

// resetEndLine is the line .github/scripts/dispatch-browser-shard-record.sh counts as a reset and
// orders by the block's time: the server's own `LOG:  ` and the words after it, then two numbers
// of milliseconds, the second after "block".
var resetEndLine = regexp.MustCompile(`^reset: people and sessions [0-9]+ ms; the block [0-9]+ ms$`)

// The reset writes, at LOG, the line the shard record reads (resetEndLine), from the RAISE of its
// block's source. The test reads the server's own message: its connections ask for LOG messages
// (client_min_messages), as the server writes them to its log, and the statement the hook sends
// holds the RAISE that writes it.
func TestResetHookWritesTheLineTheShardRecordReads(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var logged []string
	statements := &storetest.StatementRecorder{}
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["client_min_messages"] = "log"
		config.ConnConfig.Tracer = statements
		config.ConnConfig.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
			if notice.Severity == "LOG" {
				mu.Lock()
				logged = append(logged, notice.Message)
				mu.Unlock()
			}
		}
	})
	rig := newResetRig(t, testServerOptions{store: database})

	rig.reset(t, nil)

	mu.Lock()
	lines := slices.Clone(logged)
	mu.Unlock()
	var ends []string
	for _, line := range lines {
		if strings.HasPrefix(line, "reset: people and sessions") {
			ends = append(ends, line)
		}
	}
	if len(ends) != 1 || !resetEndLine.MatchString(ends[0]) {
		t.Errorf("the reset's LOG lines ending it = %q, want one matching %s; every LOG line: %q", ends, resetEndLine, lines)
	}
	const raise = `RAISE LOG 'reset: people and sessions % ms; the block % ms'`
	sent := false
	for _, statement := range statements.Statements() {
		if strings.HasPrefix(statement, "DO $reset$") && strings.Contains(statement, raise) {
			sent = true
		}
	}
	if !sent {
		t.Errorf("no statement the hook sent holds %s", raise)
	}
}
