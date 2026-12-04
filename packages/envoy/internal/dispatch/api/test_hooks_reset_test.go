//go:build testhooks

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/testgate"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/pglisten"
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

// canonicalSeedControlOp strips /api/v1 or /api/v2 from a hook operation name ("METHOD /api/...")
// and reports whether it is one of the seed or control operations under /_test/seed/,
// /_test/dashboard/builds or /_test/faults that after_every_seed_kind must cover.
func canonicalSeedControlOp(operation string) (string, bool) {
	method, path, ok := strings.Cut(operation, " ")
	if !ok {
		return "", false
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		if rest, cut := strings.CutPrefix(path, prefix); cut {
			if strings.HasPrefix(rest, "/_test/seed/") ||
				rest == "/_test/dashboard/builds" ||
				strings.HasPrefix(rest, "/_test/dashboard/builds/") ||
				rest == "/_test/faults" ||
				strings.HasPrefix(rest, "/_test/faults/") {
				return method + " " + rest, true
			}
		}
	}
	return "", false
}

// requireResetMatchesBaseline compares database against a baseline's reduced table rows and
// sequence states, as migrated_state_parity and sequences_restarted do.
func requireResetMatchesBaseline(t *testing.T, database *store.Store, wantTables map[string][]string, wantSeqs map[string]sequenceState) {
	t.Helper()
	for _, difference := range tableDifferences(tableRows(t, database, true), wantTables, "block_index_event_cursors") {
		t.Error(difference)
	}
	requireBlockIndexCursorsAtZero(t, database)
	gotSeqs := sequenceStates(t, database)
	if names, wanted := slices.Sorted(maps.Keys(gotSeqs)), slices.Sorted(maps.Keys(wantSeqs)); !slices.Equal(names, wanted) {
		t.Errorf("the sequences of public are %q, want the fresh database's %q", names, wanted)
		return
	}
	for _, name := range slices.Sorted(maps.Keys(wantSeqs)) {
		if gotSeqs[name] != wantSeqs[name] {
			t.Errorf("%s reads %s after the reset, want %s as a fresh database holds it", name, gotSeqs[name], wantSeqs[name])
		}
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
	// Not parallel: the reset closes the process's one test gate (testgate.Close), which waits for
	// every gated pass inside it, so it may not run beside a parallel test that holds one open.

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

	// What a process keeps in memory that a route answers from, and that the emptied database
	// leaves wrong, is forgotten by the reset.
	t.Run("process_caches_cleared", func(t *testing.T) {
		t.Parallel()

		// The listener's roster a route status was built from: the reset empties route_roster, so
		// the stored answer reads as never sent, and a roster the process still held from before
		// would serve every read after it (readRouteRoster). The server keeps a stored answer past
		// the run, as DISPATCH_TEST_ROSTER_UNCACHED does not, and the read after the reset sees a
		// session the listener has since ended. The negative control keeps the roster, which
		// serves the session as live.
		t.Run("roster", func(t *testing.T) {
			t.Parallel()
			roster := &fakeRoster{}
			roster.set("ses-sre", "sre")
			rig := newResetRig(t, testServerOptions{envoyURL: fakeRosterListener(t, roster), clock: clocktest.Held()})
			rig.served.rosters.ttl = pastTheRun
			if got := sreReach(readRoster(t, rig.served, t.Context())); got != "live ses-sre" {
				t.Fatalf("role:sre before the reset: %s, want live ses-sre", got)
			}

			rig.reset(t, nil)

			roster.end("ses-sre")
			if got := sreReach(readRoster(t, rig.served, t.Context())); got != "no_holder null" {
				t.Fatalf("role:sre after the reset and the session's end: %s, want no_holder null: the roster read before the reset still serves", got)
			}
		})

		// The process's copy of github_read_attempts, which GET /healthz answers from
		// (githubreads.Copy), reloads only on githubreads.Channel, which a delete does not send: the
		// reset's transaction sends it, so the copy reloads the emptied table and its entries read
		// as no attempt. A probe on a channel of the copy's own connection, sent after the reset
		// answered, arrives after every notice the reset sent, so the copy's wake has been
		// signalled by then or never will be. The negative control sends no notice: the copy keeps
		// the attempt, which the probe finds unannounced.
		t.Run("github_reads", func(t *testing.T) {
			t.Parallel()
			rig := newResetRig(t, testServerOptions{})
			const probe = "dispatch_test_reset_probe"
			listeners := &pglisten.Hub{Dial: rig.database.Pool.Listener}
			var mu sync.Mutex
			var notices []string
			listeners.Handle(githubreads.Channel, func(payload string) {
				mu.Lock()
				notices = append(notices, payload)
				mu.Unlock()
			})
			wake := listeners.Wake(githubreads.Channel)
			probed := make(chan struct{}, 1)
			listeners.Handle(probe, func(string) { signal(probed) })
			copied := &githubreads.Copy{}
			attempts := store.NewGitHubReadAttempts(rig.database.Pool)
			ctx, stop := context.WithCancel(context.Background())
			var running sync.WaitGroup
			running.Go(func() { listeners.Run(ctx) })
			running.Go(func() { copied.Run(ctx, attempts.All, wake, nil) })
			t.Cleanup(func() {
				stop()
				testwait.Returns(t, "the copy of the GitHub reads and its listener to stop", running.Wait)
			})
			if err := attempts.Record(t.Context(), githubreads.CIReconcile, false, "the read failed before the reset"); err != nil {
				t.Fatalf("record an attempt: %v", err)
			}
			testwait.Until(t, "the copy to hold the recorded attempt", func() (int, bool) {
				rows, _ := copied.Rows()
				_, held := rows[githubreads.CIReconcile]
				return len(rows), held
			})
			mu.Lock()
			heard := len(notices)
			mu.Unlock()

			rig.reset(t, nil)

			execEach(t, rig.database, `select pg_notify('`+probe+`', 'after the reset')`)
			testwait.Receive(t, "the probe sent after the reset", probed)
			mu.Lock()
			after := slices.Clone(notices[heard:])
			mu.Unlock()
			if !slices.Contains(after, "reset") {
				rows, _ := copied.Rows()
				t.Fatalf("the reset sent no notice on %s (heard after it: %q), so the copy keeps %v", githubreads.Channel, after, rows)
			}
			testwait.Until(t, "the copy to hold no attempt after the reset", func() (int, bool) {
				rows, _ := copied.Rows()
				return len(rows), len(rows) == 0
			})
		})
	})
	// After writes of each kind the browser rows seed (each writing hook under /_test/seed/,
	// /_test/dashboard/builds or /_test/faults, and each product route onto which former harness
	// SQL writes moved), a reset brings every table and every sequence back to the migrated
	// baseline. The completeness check holds the cases against the hooks' OpenAPI document so a
	// seed or control hook added without a case fails here naming the operation.
	t.Run("after_every_seed_kind", func(t *testing.T) {
		type seedResetCase struct {
			name   string
			hookOp string
			seed   func(t *testing.T, rig resetRig)
		}
		cases := []seedResetCase{
			{
				name:   "seed_timestamps",
				hookOp: "POST /_test/seed/timestamps",
				seed: func(t *testing.T, rig resetRig) {
					issue := createInteractionIssue(t, rig.handler, "TIME", "Seed timestamps reset", "# Spec\n")
					comment := decodeBody[model.Comment](t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
						"body": "Timestamped comment",
					}, "alice"))
					msg := createIssueMessage(t, rig.handler, issue.Key, map[string]any{"body": "Timestamped message"}, "alice")
					askID := createIssueAsk(t, rig.handler, issue.Key, "Timestamped ask?")
					handoff := decodeBody[model.HandoffSummary](t, postHandoff(t, rig.handler, issue.Key, "plan", `{"summary":"Planned"}`))
					evs := decodeBody[[]model.Event](t, dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice"))
					if len(evs) == 0 {
						t.Fatal("issue wrote no event")
					}
					for _, body := range []map[string]any{
						{"event": map[string]any{"id": evs[0].ID, "created_at": "2026-01-02T03:04:05Z"}},
						{"issue": map[string]any{"key": issue.Key, "interval": "12 minutes"}},
						{"comment": map[string]any{"id": comment.ID, "created_at": "2026-01-02T03:04:05.123456Z"}},
						{"message": map[string]any{"id": msg.ID, "created_at": "2026-01-02T03:04:05.1235Z"}},
						{"ask": map[string]any{"id": askID, "back_by": "45 minutes"}},
						{"handoff": map[string]any{"id": handoff.ID, "created_at": "2026-01-02T03:04:05Z"}},
					} {
						requireHookOK(t, "POST /api/v1/_test/seed/timestamps", postSeedHook(t, rig.handler, "/api/v1/_test/seed/timestamps", body))
					}
					var counts [6]int
					if err := rig.database.Pool.QueryRow(context.Background(), `
						select (select count(*) from events where issue_key = $1),
							(select count(*) from issues where key = $1),
							(select count(*) from comments where id = $2::uuid),
							(select count(*) from messages where id = $3::uuid),
							(select count(*) from asks where id = $4::uuid),
							(select count(*) from handoffs where id = $5::uuid)
					`, issue.Key, comment.ID, msg.ID, askID, handoff.ID).Scan(
						&counts[0], &counts[1], &counts[2], &counts[3], &counts[4], &counts[5]); err != nil {
						t.Fatalf("count seeded timestamp rows: %v", err)
					}
					for i, n := range counts {
						if n == 0 {
							t.Fatalf("seeded timestamp row group %d is missing before reset (counts=%v)", i, counts)
						}
					}
				},
			},
			{
				name:   "seed_issue_metadata",
				hookOp: "POST /_test/seed/issue-metadata",
				seed: func(t *testing.T, rig resetRig) {
					issue := createInteractionIssue(t, rig.handler, "META", "Seed issue metadata reset", "# Spec\n")
					comment := decodeBody[model.Comment](t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
						"body": "Service comment",
					}, "alice"))
					for _, body := range []map[string]any{
						{"next_issue_number": map[string]any{"project": "META", "next_number": 1042}},
						{"clear_issue_creator": map[string]any{"issue_key": issue.Key}},
						{"comment_author_service": map[string]any{"comment_id": comment.ID, "service": "system:serviceaccount:legion:legion-worker"}},
						{"external_link": map[string]any{"issue_key": issue.Key, "url": "javascript:alert(document.domain)"}},
						{"ref": map[string]any{"from_kind": "future", "from_id": "x#y", "to_kind": "issue", "to_id": issue.Key}},
						{"event": map[string]any{
							"issue_key": issue.Key,
							"type":      "issue.pull_request_closed",
							"actor":     map[string]any{"kind": "system", "id": "pull-request-close"},
							"payload": map[string]any{
								"repo": "acme/widgets", "number": 42, "url": "https://github.com/acme/widgets/pull/42",
								"rule": "done", "status": "done", "since": "2026-09-10T12:00:00Z",
								"comment_id": 123, "comment_url": "https://github.com/acme/widgets/pull/42#issuecomment-123",
							},
						}},
						{"event": map[string]any{
							"issue_key": issue.Key,
							"type":      "message.created",
							"actor": map[string]any{
								"kind": "session", "id": "e2e-planner-1",
								"origin": map[string]any{"session_title": "Planner, first run"},
							},
							"payload": map[string]any{},
							"back_by": "4 days",
						}},
					} {
						requireHookOK(t, "POST /api/v1/_test/seed/issue-metadata", postSeedHook(t, rig.handler, "/api/v1/_test/seed/issue-metadata", body))
					}
					var links, futureRefs, prClosed, titles int
					if err := rig.database.Pool.QueryRow(context.Background(), `
						select (select count(*) from issue_external_links where issue_key = $1),
							(select count(*) from refs where from_kind = 'future' and to_id = $1),
							(select count(*) from events where issue_key = $1 and type = 'issue.pull_request_closed'),
							(select count(*) from session_titles where session_id = 'e2e-planner-1')
					`, issue.Key).Scan(&links, &futureRefs, &prClosed, &titles); err != nil {
						t.Fatalf("count seeded issue-metadata rows: %v", err)
					}
					if links != 1 || futureRefs != 1 || prClosed != 1 || titles != 1 {
						t.Fatalf("seeded issue-metadata counts = links:%d refs:%d prClosed:%d titles:%d, want 1 each",
							links, futureRefs, prClosed, titles)
					}
				},
			},
			{
				name:   "seed_comments",
				hookOp: "POST /_test/seed/comments",
				seed: func(t *testing.T, rig resetRig) {
					issue := createInteractionIssue(t, rig.handler, "COMM", "Seed comments reset", "# Spec\n")
					askID := createIssueAsk(t, rig.handler, issue.Key, "Which one?")
					first := decodeBody[model.Comment](t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
						"body": "The first comment.",
					}, "alice"))
					user := map[string]any{"kind": "user", "id": "alice"}
					session := map[string]any{"kind": "session", "id": "e2e-agent"}
					for _, body := range []map[string]any{
						{"comment": map[string]any{"issue_key": issue.Key, "author": session, "body": decisionBlockBody}},
						{"comment": map[string]any{"issue_key": issue.Key, "author": session, "body": "In the ask's thread.", "ask_id": askID}},
						{"comment": map[string]any{"issue_key": issue.Key, "author": user, "body": "The twin.", "id": first.ID[:8] + "-1111-4111-8111-111111111111"}},
						{"bulk_reply_threads": map[string]any{
							"issue_key": issue.Key, "count": 3, "login": "alice", "session_id": "e2e-thread-session", "prefix": "Mirror", "older_than": 30,
						}},
						{"scale_comments": map[string]any{
							"issue_key": issue.Key, "roots": 4, "replies": 2, "root_author": user, "reply_author": session,
							"root_body": "Comment {n} on the copy.", "reply_body": "Reply {n} to the first comment on the copy.",
						}},
					} {
						requireHookWrote(t, "POST /api/v1/_test/seed/comments", postSeedHook(t, rig.handler, "/api/v1/_test/seed/comments", body))
					}
					var comments, unreadThreads, createdEvents, blockStates int
					if err := rig.database.Pool.QueryRow(context.Background(), `
						select (select count(*) from comments where issue_key = $1),
							(select count(*) from user_threads where login = 'alice' and unread),
							(select count(*) from events where issue_key = $1 and type = 'comment.created'),
							(select count(*) from comment_block_state)
					`, issue.Key).Scan(&comments, &unreadThreads, &createdEvents, &blockStates); err != nil {
						t.Fatalf("count seeded comment rows: %v", err)
					}
					// The product's comment, the three written singly, the six of three threads and the
					// six of the scale write; the product's and the scale write's are the events. The
					// threads alice has unread are the three of the bulk write and the one the scale
					// write's replies answer.
					if comments != 1+3+6+6 || unreadThreads != 3+1 || createdEvents != 1+6 || blockStates != comments {
						t.Fatalf("seeded comment counts = comments:%d unread:%d comment.created events:%d block states:%d, want 16, 4, 7 and a block state for each comment",
							comments, unreadThreads, createdEvents, blockStates)
					}
				},
			},
			{
				name:   "seed_messages",
				hookOp: "POST /_test/seed/messages",
				seed: func(t *testing.T, rig resetRig) {
					issue := createInteractionIssue(t, rig.handler, "MESS", "Seed messages reset", "# Spec\n")
					for _, body := range []map[string]any{
						{"message": map[string]any{
							"issue_key": issue.Key, "author": map[string]any{"kind": "session", "id": "e2e-agent"}, "body": decisionBlockBody,
						}},
						{"bulk_agent_threads": map[string]any{
							"count": 3, "login": "alice", "session_id": "e2e-thread-session", "prefix": "Rollout",
						}},
					} {
						requireHookWrote(t, "POST /api/v1/_test/seed/messages", postSeedHook(t, rig.handler, "/api/v1/_test/seed/messages", body))
					}
					var onIssue, direct int
					if err := rig.database.Pool.QueryRow(context.Background(), `
						select (select count(*) from messages where issue_key = $1),
							(select count(*) from messages where issue_key is null)
					`, issue.Key).Scan(&onIssue, &direct); err != nil {
						t.Fatalf("count seeded message rows: %v", err)
					}
					if onIssue != 1 || direct != 6 {
						t.Fatalf("seeded message counts = on the issue:%d direct:%d, want 1 and 6", onIssue, direct)
					}
				},
			},
			{
				name: "product_patch_issue_external_links",
				seed: func(t *testing.T, rig resetRig) {
					issue := createInteractionIssue(t, rig.handler, "LINK", "Patched external link", "# Spec\n")
					if patched := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
						"external_links": []map[string]any{{"kind": "url", "url": "https://docs.example.com/runbooks/stage-4b"}},
					}, "alice"); patched.Code != http.StatusOK {
						t.Fatalf("patch issue external_links: status=%d body=%s", patched.Code, patched.Body.String())
					}
					var links int
					if err := rig.database.Pool.QueryRow(context.Background(),
						`select count(*) from issue_external_links where issue_key = $1`, issue.Key).Scan(&links); err != nil || links != 1 {
						t.Fatalf("patched external links count = %d (%v), want 1", links, err)
					}
				},
			},
		}

		// Completeness check against the test hooks' OpenAPI document: every operation under
		// /_test/seed/, /_test/dashboard/builds or /_test/faults (in either /api/v1 or /api/v2
		// alias) must be named by a case above.
		document := readOpenAPIHooks(t)
		required := map[string]bool{}
		for op := range document.described {
			if canonical, needed := canonicalSeedControlOp(op); needed {
				required[canonical] = true
			}
		}
		covered := map[string]bool{}
		for _, tc := range cases {
			if tc.hookOp != "" {
				covered[tc.hookOp] = true
				if !required[tc.hookOp] {
					t.Errorf("after_every_seed_kind names %s, which is not a seed or control operation in %s", tc.hookOp, OpenAPITestHooksDocumentPath)
				}
			}
		}
		for _, op := range slices.Sorted(maps.Keys(required)) {
			if !covered[op] {
				t.Errorf("%s declares %s, which after_every_seed_kind has no case for", OpenAPITestHooksDocumentPath, op)
			}
		}

		baseline := resetBaseline(t)
		wantTables := tableRows(t, baseline, true)
		wantSeqs := sequenceStates(t, baseline)

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				rig := newResetRig(t, testServerOptions{})
				tc.seed(t, rig)
				rig.reset(t, nil)
				requireResetMatchesBaseline(t, rig.database, wantTables, wantSeqs)
			})
		}
	})
}

// A table, a column or a sequence a later migration adds is reset with no change to the reset or
// to the harness: the hook reads them from the catalog.
func TestResetHookCoversAddedAndChangedMigrationTablesWithoutE2EChange(t *testing.T) {
	// Not parallel: the reset closes the process's one test gate (testgate.Close), which waits for
	// every gated pass inside it, so it may not run beside a parallel test that holds one open.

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
//
// It runs on two processes of this build, and the reset resets no reader of either: an events
// subscription open on a GET /ws/live socket of each before the request is still open after it,
// with no ended frame, and is sent the next event written; each process's horizons stand on the
// generations they stood on before the request; and a block-index tick of each commits its cursor
// again, its fence released. The negative control is a clean-up that resets the readers after a
// rollback, which ends both subscriptions.
func TestResetHookAbortedAfterTheSequenceRewindKeepsEveryKeyFree(t *testing.T) {
	// Not parallel: the reset closes the process's one test gate (testgate.Close), which waits for
	// every gated pass inside it, so it may not run beside a parallel test that holds one open.
	rig := newResetRig(t, testServerOptions{})
	ctx := context.Background()
	fixture := seedResetFixture(t, rig)
	var above int
	if err := rig.database.Pool.QueryRow(ctx,
		`select count(*) from graph_tuples where from_kind not in ('supertag', 'attribute')`).Scan(&above); err != nil || above == 0 {
		t.Fatalf("graph_tuples holds %d rows beside the block schema's (%v), want some, so the rewind has rows to bring back", above, err)
	}
	peer := secondResetProcess(t, rig.database)
	served := httptest.NewServer(rig.handler)
	t.Cleanup(served.Close)
	here := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(served.URL, "http")+"/ws/live", withBearer("agent-token")).servedBy(rig.database).read()
	there := peer.dial(t)
	subscribeEvents(t, here, "events", nil)
	subscribeEvents(t, there, "events", nil)
	marks := map[string][]horizonMark{"this process": rig.served.horizonMarks(), "the peer": peer.served.horizonMarks()}
	quiesceDocumentRooms(t, rig.handler)
	rows, sequences := tableRows(t, rig.database, false), sequenceStates(t, rig.database)

	rig.served.hooks.resetFailAfter.Store(true)
	failed := postReset(t, rig.handler, nil)
	if failed.Code != http.StatusInternalServerError || !strings.Contains(failed.Body.String(), `"code":"TEST_HOOK_FAILED"`) {
		t.Fatalf("a reset failed after its sequence statements answered %d %s, want 500 TEST_HOOK_FAILED", failed.Code, failed.Body.String())
	}

	// The horizons of the open subscriptions write the safe horizon they prove into event_horizon
	// whenever they prove one, which neither the test nor the reset does.
	for _, difference := range tableDifferences(tableRows(t, rig.database, false), rows, "event_horizon") {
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

	for process, held := range marks {
		for _, mark := range held {
			if got := mark.horizon.Generation(); got != mark.generation {
				t.Errorf("%s's horizon made at %s stands at generation %d after the failed reset, want %d as before it", process, mark.site, got, mark.generation)
			}
		}
	}
	renameIssue(t, rig.handler, fixture.issue, "Renamed after the failed reset")
	next := eventHead(t, rig.database)
	expectEventsInOrder(t, here, "events", next)
	expectEventsInOrder(t, there, "events", next)
	for process, documents := range map[string]*docs.Service{"this process": rig.deps.Docs.(*docs.Service), "the peer": peer.documents} {
		renameIssue(t, rig.handler, fixture.issue, "Renamed before "+process+"'s block-index tick")
		head := eventHead(t, rig.database)
		testwait.Until(t, fmt.Sprintf("a block-index tick of %s to commit its cursor at event %d", process, head), func() (int64, bool) {
			if _, err := documents.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil); err != nil {
				t.Fatalf("a block-index tick of %s: %v", process, err)
			}
			cursor := blockIndexCursor(t, rig.database)
			return cursor, cursor >= head
		})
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
	// Not parallel: the reset closes the process's one test gate (testgate.Close), which waits for
	// every gated pass inside it, so it may not run beside a parallel test that holds one open.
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

// A concurrent reader of a table the reset is waiting to lock completes without waiting for the
// transaction that holds the table: each blocking wait of the reset's lock loop is bounded at
// 100 ms (lock_timeout), so an ACCESS SHARE request queued behind the reset's ACCESS EXCLUSIVE
// request passes once that try times out and lets go of its place in the lock queue. The negative
// control is an unbounded LOCK TABLE (lock_timeout 0), behind which PostgreSQL queues the reader
// for as long as the writer holds the table, so the read hits its bound.
func TestResetHookLetsAReaderPassWhileItWaitsForATable(t *testing.T) {
	// Not parallel: the reset closes the process's one test gate (testgate.Close), which waits for
	// every gated pass inside it, so it may not run beside a parallel test that holds one open.
	rig := newResetRig(t, testServerOptions{})
	ctx := t.Context()
	quiesceDocumentRooms(t, rig.handler)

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
	awaitResetWaitingFor(t, rig.database, answered, "delivery_settings")

	const readBound = 2 * time.Second
	readCtx, cancelRead := context.WithTimeout(ctx, readBound)
	defer cancelRead()
	var count int
	if err := rig.database.Pool.QueryRow(readCtx, `select count(*) from delivery_settings`).Scan(&count); err != nil {
		t.Errorf("SELECT on delivery_settings waited behind the reset past %s: %v", readBound, err)
	}
	select {
	case response := <-answered:
		t.Fatalf("the reset answered %d %s while the writer still held delivery_settings", response.Code, response.Body.String())
	default:
	}

	if err := writer.Commit(ctx); err != nil {
		t.Errorf("the writer's commit: %v", err)
	}
	requireResetAnsweredOK(t, testwait.Receive(t, "the reset's answer", answered))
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
	// Not parallel: the reset closes the process's one test gate (testgate.Close), which waits for
	// every gated pass inside it, so it may not run beside a parallel test that holds one open.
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
	// Not parallel: the reset closes the process's one test gate (testgate.Close), which waits for
	// every gated pass inside it, so it may not run beside a parallel test that holds one open.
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
	// Not parallel: the reset closes the process's one test gate (testgate.Close), which waits for
	// every gated pass inside it, so it may not run beside a parallel test that holds one open.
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
	// Not parallel: the reset closes the process's one test gate (testgate.Close), which waits for
	// every gated pass inside it, so it may not run beside a parallel test that holds one open.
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

// holdTableLock begins a transaction on database holding table in ACCESS SHARE mode, which the
// reset's transaction, taking ACCESS EXCLUSIVE on every table it writes, waits for; the test lets
// go with Rollback, and its end rolls back a transaction it did not end.
func holdTableLock(t *testing.T, database *store.Store, table string) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the holder of %s: %v", table, err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(t.Context(), `lock table `+pgx.Identifier{table}.Sanitize()+` in access share mode`); err != nil {
		t.Fatalf("hold %s: %v", table, err)
	}
	return tx
}

// awaitResetWaitingFor waits until the reset whose answer comes on answered waits in its
// transaction for table and for nothing else (resetLockWaits), which it reaches only once its
// Phase 1 has held every process; it fails at once should the reset answer first.
func awaitResetWaitingFor(t *testing.T, database *store.Store, answered <-chan *httptest.ResponseRecorder, table string) {
	t.Helper()
	testwait.Until(t, "the reset's transaction to wait for "+table+" and for nothing else", func() (string, bool) {
		select {
		case response := <-answered:
			t.Fatalf("the reset answered %d %s while the test held %s", response.Code, response.Body.String(), table)
		default:
		}
		waits, err := resetLockWaits(t.Context(), database)
		return waits, err == nil && waits == table
	})
}

// sendResetOn is sendReset with ctx as the request's context, the client's: a client that gives
// up cancels it.
func sendResetOn(ctx context.Context, handler http.Handler) *httptest.ResponseRecorder {
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/_test/reset", strings.NewReader("{}"))
	request.Header.Set("Authorization", "Bearer agent-token")
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// requireResetFailed fails t unless response is 500 TEST_HOOK_FAILED whose message holds each of
// naming.
func requireResetFailed(t *testing.T, response *httptest.ResponseRecorder, naming ...string) {
	t.Helper()
	body := response.Body.String()
	if response.Code != http.StatusInternalServerError || !strings.Contains(body, `"code":"TEST_HOOK_FAILED"`) {
		t.Fatalf("POST /api/v1/_test/reset: status=%d body=%s, want 500 TEST_HOOK_FAILED", response.Code, body)
	}
	for _, name := range naming {
		if !strings.Contains(body, name) {
			t.Fatalf("POST /api/v1/_test/reset answered %s, want it to name %s", body, name)
		}
	}
}

// newResetSocketRig is a liveSocketRig whose server has the test hooks on and is stamped with
// resetHookCommit, so a test both opens GET /ws/live sockets and resets the database under them.
func newResetSocketRig(t *testing.T, options testServerOptions) *liveSocketRig {
	t.Helper()
	options.testHooks = true
	options.buildCommit = resetHookCommit
	if options.liveSocketClock == nil {
		options.liveSocketClock = clocktest.Held()
	}
	return newLiveSocketRig(t, options, nil)
}

// runningRelayGeneration is the relay's running generation, nil when none runs.
func runningRelayGeneration(relay *eventStreamRelay) *relayGeneration {
	relay.mu.Lock()
	defer relay.mu.Unlock()
	return relay.generation
}

// requireGenerationEndedByTheReset is the relay rows' discriminator, read once the reset's POST
// has returned and while the test still holds every read of the relay (relayReads.hold), so the
// relay's own check of a replaced log (resetCursor) cannot have run: the generation that ran
// before the reset has ended, and none runs.
func requireGenerationEndedByTheReset(t *testing.T, relay *eventStreamRelay, before *relayGeneration) {
	t.Helper()
	if before == nil {
		t.Fatal("no relay generation ran before the reset, so its end proves nothing")
	}
	select {
	case <-before.ended:
	default:
		t.Fatal("the relay's generation was still running when the reset answered")
	}
	if now := runningRelayGeneration(relay); now != nil {
		t.Fatalf("a relay generation runs when the reset answered (cursor %d), want none", now.cursor)
	}
}

// requireEndedBehind fails t unless client's next frame but a heartbeat ends sub as behind.
func requireEndedBehind(t *testing.T, client *socketClient, sub string) {
	t.Helper()
	frame := client.next(t, "the end of "+sub)
	ended, ok := frame.(LiveEnded)
	if !ok || ended.Sub != sub || ended.Reason != liveEndedBehind {
		t.Fatalf("the next frame of %s = %+v, want it ended, behind", sub, frame)
	}
}

// blockIndexLoop is a document service's block-index loop (RunBlockIndexReconciliation) under its
// lease, as a server runs it, on a fake clock the test moves a tick at a time (tick).
type blockIndexLoop struct {
	fake *clocktest.Fake
	// next is the moment the loop's next tick is armed for.
	next time.Time
}

// startBlockIndexLoop runs service's block-index loop on database's leases, on a fake clock of
// its own (docs.Service.BlockIndexClockForTest), until the test ends; it answers once the loop's
// first tick, at its start, has run and armed the next.
func startBlockIndexLoop(t *testing.T, service *docs.Service, database *store.Store) *blockIndexLoop {
	t.Helper()
	start := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	loop := &blockIndexLoop{fake: clocktest.New(start), next: start.Add(docs.BlockIndexReconcileInterval)}
	service.BlockIndexClockForTest(loop.fake)
	leases := storetest.Leases(t, database.Pool)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.RunBlockIndexReconciliation(ctx, leases)
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the block-index loop to return", done)
	})
	loop.fake.AwaitArmedAt(t, "the block-index loop's second tick", loop.next)
	return loop
}

// due moves the loop's clock to its next tick, which then runs, and answers the moment the tick
// after it will be armed for once it has run.
func (l *blockIndexLoop) due() time.Time {
	l.fake.Set(l.next)
	l.next = l.next.Add(docs.BlockIndexReconcileInterval)
	return l.next
}

// tick runs the loop's next tick and waits until it has run (it arms the one after).
func (l *blockIndexLoop) tick(t *testing.T) {
	t.Helper()
	l.fake.AwaitArmedAt(t, "the block-index loop's tick after the one the test made due", l.due())
}

// tickUntil runs the loop's ticks until done holds, which what names.
func (l *blockIndexLoop) tickUntil(t *testing.T, what string, done func() (string, bool)) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		if read, ok := done(); ok {
			return read, true
		}
		l.tick(t)
		return done()
	})
}

// blockIndexCursor is the newest event any block-index cursor of database has read to, 0 where
// none has.
func blockIndexCursor(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var cursor int64
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(event_id), 0) from block_index_event_cursors`).Scan(&cursor); err != nil {
		t.Fatalf("read the block-index cursors: %v", err)
	}
	return cursor
}

// appendAsThePreviousBuild appends one event of eventType on issue, through the broker under the issue's
// owner lock, as a write of the release before does (no node stated), and answers its id: write,
// when set, writes its rows in the same transaction first and answers the event's payload, which
// is {} without it.
func appendAsThePreviousBuild(t *testing.T, database *store.Store, issue, eventType string, actor model.Actor, write func(ctx context.Context, tx pgx.Tx) any) int64 {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write of %s: %v", eventType, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issue)); err != nil {
		t.Fatalf("take issue %s's owner lock: %v", issue, err)
	}
	var payload any = map[string]any{}
	if write != nil {
		payload = write(ctx, tx)
	}
	appended, err := events.NewBroker().Append(ctx, tx, model.Event{IssueKey: &issue, Type: eventType, Actor: actor, Payload: payload})
	if err != nil {
		t.Fatalf("append %s on %s: %v", eventType, issue, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %s on %s: %v", eventType, issue, err)
	}
	return appended.ID
}

// seedIssueWithoutEvents writes project and its issue <project>-1 as rows alone, with no event,
// as the release before's seed leaves them, so the first event a test appends on the issue is the
// log's next id.
func seedIssueWithoutEvents(t *testing.T, database *store.Store, project string) string {
	t.Helper()
	issue := project + "-1"
	execEach(t, database,
		`insert into projects (key, name, default_assignee) values ('`+project+`', '`+project+`', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('`+issue+`', '`+project+`', 1, 'One', '{"kind":"user","id":"alice"}', 'U')`,
	)
	return issue
}

// resetAlice is the person the rows these tests write as the release before name as their actor.
var resetAlice = model.Actor{Kind: "user", ID: "alice"}

// Every reader of the event log a process runs reads the first event written after a reset: each
// is started before the reset, reads past event 3, and, untouched by the test across the reset,
// shows the effect of processing the new log's event 1 after it. Not parallel: the rows hold
// passes inside the process's one test gate, at which the resets of the tests beside them would
// wait, and close it themselves.
func TestResetHookReadersStartedBeforeItReadTheFirstEventAfterIt(t *testing.T) {
	// Not parallel: the reset closes the process's one test gate (testgate.Close), which waits for
	// every gated pass inside it, so it may not run beside a parallel test that holds one open.
	// The relay reads the new log from its first event: a socket made after the reset is sent event
	// 1 live, and one resuming from 0 is replayed it. The relay's own reset check is held off
	// (holdRelayReads) from the reset to the discriminator, so it is the hook that ended the
	// generation (requireGenerationEndedByTheReset). The negative control is a ResetForTest that
	// does not end the running generation, which the discriminator finds still running.
	t.Run("live_events_subscription", func(t *testing.T) {
		rig := newResetSocketRig(t, testServerOptions{})
		relay := rig.served.eventRelay
		reads := holdRelayReads(t, relay)
		before := rig.dial(t, withBearer("agent-token"))
		subscribeEvents(t, before, "events", nil)
		issue := createPlainIssue(t, rig.handler, "OLD")
		renameIssue(t, rig.handler, issue, "Renamed before the reset")
		old := eventHead(t, rig.database)
		if old < 3 {
			t.Fatalf("the log stands at event %d before the reset, want past 3", old)
		}
		expectEventsInOrder(t, before, "events", old)
		reads.hold(t)
		running := runningRelayGeneration(relay)
		horizon := rig.served.horizon().Generation()

		requireResetAnsweredOK(t, postReset(t, rig.handler, nil))

		requireGenerationEndedByTheReset(t, relay, running)
		if got := rig.served.horizon().Generation(); got <= horizon {
			t.Fatalf("the shared horizon stands at generation %d when the reset answered, want above %d", got, horizon)
		}
		reads.release()
		cold := rig.dial(t, withBearer("agent-token"))
		if start := subscribeEvents(t, cold, "events", nil); start != 0 {
			t.Fatalf("a socket subscribed after the reset starts after event %d, want 0 on the emptied log", start)
		}
		createPlainIssue(t, rig.handler, "NEW")
		if _, first := nextEvent(t, cold, "events"); first.ID != 1 || first.Type != "project.created" {
			t.Fatalf("the first event sent live after the reset = %+v, want event 1, the new log's project.created", first)
		}
		replayed := rig.dial(t, withBearer("agent-token"))
		if start := subscribeEvents(t, replayed, "events", new(int64(0))); start != 0 {
			t.Fatalf("a socket resuming from 0 starts after event %d, want 0", start)
		}
		if _, first := nextEvent(t, replayed, "events"); first.ID != 1 || first.Type != "project.created" {
			t.Fatalf("the first event replayed from 0 after the reset = %+v, want event 1, the new log's project.created", first)
		}

		// A subscription open at the reset, and one opening across it, are ended (behind) on the
		// socket, which stays open: (i) one subscribed and read to event 3, with the relay's reads
		// held as above; (ii) one whose relay start the test holds once it has read its first
		// cursor, accepted before the reset and let go after it and after event 1 committed, which
		// installs no generation. The negative controls: no end of the generation in ResetForTest,
		// which the discriminator of (i) finds running; and no check of the epoch, where (ii)'s
		// start installs a generation and its socket is sent events_start.
		t.Run("ended_at_reset", func(t *testing.T) {
			rig := newResetSocketRig(t, testServerOptions{})
			relay := rig.served.eventRelay
			var armed atomic.Bool
			startRead, letStartGo := make(chan struct{}), make(chan struct{})
			releaseStart := sync.OnceFunc(func() { close(letStartGo) })
			rig.served.hooks.afterRelayStartRead = func(ctx context.Context) {
				if armed.CompareAndSwap(true, false) {
					close(startRead)
					select {
					case <-letStartGo:
					case <-ctx.Done():
					}
				}
			}
			t.Cleanup(releaseStart)
			reads := holdRelayReads(t, relay)

			open := rig.dial(t, withBearer("agent-token"))
			subscribeEvents(t, open, "open", nil)
			issue := createPlainIssue(t, rig.handler, "OLD")
			renameIssue(t, rig.handler, issue, "Renamed before the reset")
			expectEventsInOrder(t, open, "open", eventHead(t, rig.database))
			reads.hold(t)
			running := runningRelayGeneration(relay)
			requireResetAnsweredOK(t, postReset(t, rig.handler, nil))
			requireGenerationEndedByTheReset(t, relay, running)
			reads.release()
			requireEndedBehind(t, open, "open")

			armed.Store(true)
			across := rig.dial(t, withBearer("agent-token"))
			sendEventsSubscribe(t, across, "across", nil)
			testwait.Receive(t, "the relay's start for the subscription to read its first cursor", startRead)
			requireResetAnsweredOK(t, postReset(t, rig.handler, nil))
			createPlainIssue(t, rig.handler, "NEW")
			releaseStart()
			requireEndedBehind(t, across, "across")
			if now := runningRelayGeneration(relay); now != nil {
				t.Fatalf("the start the reset crossed installed a generation at cursor %d, want none", now.cursor)
			}
		})
	})

	// The delivery hub's generation is ended and started again with the same subscription: a
	// recompute of the old generation held across the reset sends nothing once let go, the
	// subscription's next body frame is the snapshot of the emptied database once delivery is
	// configured again (the change log's seq 1), and the change after it (seq 2) reaches it as a
	// delta. Negative controls: a ResetForTest that keeps the old generation and only re-arms the
	// snapshot, whose held recompute sends its pre-reset body, naming the old pull requests; and a
	// Phase 3 that does not reset the hub, whose subscription is sent a delta and no snapshot.
	t.Run("delivery_hub_recompute", func(t *testing.T) {
		rig := newResetRig(t, testServerOptions{})
		hub := rig.served.deliveryHub
		var holdNext atomic.Bool
		reading, letGo := make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(letGo) })
		hub.observe = func(note deliveryHubNote) {
			if note.what == "recompute read" && strings.HasPrefix(note.view, deliveryLiveTimeline) && holdNext.CompareAndSwap(true, false) {
				close(reading)
				<-letGo
			}
		}
		t.Cleanup(release)
		seedHubSettings(t, rig.database)
		conn := newFakeLiveConn()
		hub.Subscribe(conn, subscribeFrame("t", presetView(deliveryLiveTimeline, 7, "")))
		conn.snapshot(t, "t")
		for _, number := range []int{1, 3} {
			upsertPR(t, rig.database, hubPR(number, time.Now().Add(-time.Hour)))
			nextDeltaNaming(t, conn, "t", deliveryLiveTimeline, nil, number)
		}
		holdNext.Store(true)
		upsertPR(t, rig.database, hubPR(4, time.Now().Add(-time.Hour)))
		testwait.Receive(t, "a recompute of the timeline, held between its read and its answer", reading)

		requireResetAnsweredOK(t, postReset(t, rig.handler, nil))
		release()

		seedHubSettings(t, rig.database)
		awaitHubChangeCursor(t, hub, 1)
		snapshot := awaitSnapshotOnceConfigured(t, conn, "t", rig.handler, 1, 3, 4)
		upsertPR(t, rig.database, hubPR(2, time.Now().Add(-time.Hour)))
		held, delta := nextDeltaNaming(t, conn, "t", deliveryLiveTimeline, snapshot.Body, 2, 1, 3, 4)
		awaitHubChangeCursor(t, hub, 2)
		requireLandsOnGET(t, rig.handler, deliveryLiveTimeline, held, delta, "")
	})

	// The block index commits no cursor of the old log across the reset, whichever way a tick
	// meets it: (a) a tick paused after it read the safe horizon before the reset began, which
	// Phase 1's gate waits for and the test lets go of once the gate names its lease; (b) a tick
	// that falls due while the reset's transaction waits, held at the gate until Phase 3 has run.
	// The cursors stand at 0 after both. The same loop then indexes the new log's event 1, a
	// comment's creation whose row names no node: the comment's node is written and its row
	// names it, and the cursor reads 1.
	t.Run("docs_block_index", func(t *testing.T) {
		rig := newResetRig(t, testServerOptions{})
		service, ok := rig.deps.Docs.(*docs.Service)
		if !ok {
			t.Fatal("the test server holds no document service to run the block index with")
		}
		loop := startBlockIndexLoop(t, service, rig.database)
		issue := createPlainIssue(t, rig.handler, "BLOK")
		renameIssue(t, rig.handler, issue, "Renamed before the reset")
		old := eventHead(t, rig.database)
		loop.tickUntil(t, fmt.Sprintf("the block index to read through event %d", old), func() (string, bool) {
			cursor := blockIndexCursor(t, rig.database)
			return fmt.Sprintf("cursor %d", cursor), cursor >= old && cursor >= 3
		})

		var pause atomic.Bool
		paused, letGo := make(chan int64, 1), make(chan struct{})
		release := sync.OnceFunc(func() { close(letGo) })
		service.AfterBlockIndexSafeReadForTest(func(ctx context.Context, safe int64) {
			if pause.CompareAndSwap(true, false) {
				paused <- safe
				select {
				case <-letGo:
				case <-ctx.Done():
				}
			}
		})
		t.Cleanup(func() {
			service.AfterBlockIndexSafeReadForTest(nil)
			release()
		})
		pause.Store(true)
		after := loop.due()
		if safe := testwait.Receive(t, "a tick paused after reading the safe horizon", paused); safe < 3 {
			t.Fatalf("the paused tick read the safe horizon at %d, want past 3", safe)
		}
		blocker := holdTableLock(t, rig.database, "issues")
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- sendReset(rig.handler) }()
		testwait.Until(t, "the reset's gate to wait for the paused tick's lease", func() ([]string, bool) {
			waiting := testgate.WaitingOn()
			return waiting, slices.Contains(waiting, docs.BlockIndexLease)
		})
		release()
		loop.fake.AwaitArmedAt(t, "the tick after the paused one", after)
		awaitResetWaitingFor(t, rig.database, answered, "issues")
		if cursor := blockIndexCursor(t, rig.database); cursor < old {
			t.Fatalf("the cursors stand at %d before the reset's transaction, want the paused tick's commit rolled back, not a cursor moved back", cursor)
		}
		after = loop.due()
		testwait.Until(t, "the tick due during the reset to be held at the gate", func() ([]string, bool) {
			waiters := testgate.Waiters()
			return waiters, slices.Contains(waiters, docs.BlockIndexLease)
		})
		if err := blocker.Rollback(t.Context()); err != nil {
			t.Fatalf("let go of issues: %v", err)
		}
		requireResetAnsweredOK(t, testwait.Receive(t, "the reset's answer", answered))
		loop.fake.AwaitArmedAt(t, "the tick after the one held at the gate", after)
		if cursor := blockIndexCursor(t, rig.database); cursor != 0 {
			t.Fatalf("the block-index cursors stand at %d after the reset and both ticks, want 0: a tick committed a cursor of the old log", cursor)
		}

		project := seedIssueWithoutEvents(t, rig.database, "BLOK")
		var comment string
		id := appendAsThePreviousBuild(t, rig.database, project, "comment.created", resetAlice, func(ctx context.Context, tx pgx.Tx) any {
			if err := tx.QueryRow(ctx, `insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'Indexed after the reset.') returning id::text`, project).Scan(&comment); err != nil {
				t.Fatalf("write the comment: %v", err)
			}
			return map[string]any{"id": comment, "issue_key": project, "body": "Indexed after the reset."}
		})
		if id != 1 {
			t.Fatalf("the comment's event is %d, want the new log's first", id)
		}
		loop.tickUntil(t, "the block index to index event 1's comment", func() (string, bool) {
			var cursor int64
			var named, node bool
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select coalesce((select max(event_id) from block_index_event_cursors), 0),
					(select node_kind is not null from comments where id = $1::uuid),
					exists (select 1 from graph_nodes where kind = $2 and id = $1::text)`, comment, graphstore.KindComment).Scan(&cursor, &named, &node); err != nil {
				t.Fatalf("read what the block index made of event 1: %v", err)
			}
			return fmt.Sprintf("cursor %d, the comment names a node %t, its node is written %t", cursor, named, node), cursor == 1 && named && node
		})
	})

	// The keyword fill's goroutine, started before the reset and run on the shared horizon, indexes
	// the new log's event 1 into search_text_versions.
	t.Run("textversions_fill", func(t *testing.T) {
		rig := newResetRig(t, testServerOptions{})
		fill := startKeywordFillOn(t, rig)
		broker := events.NewBroker()
		textversionstest.SeedProject(t, rig.database)
		textversionstest.AwaitRows(t, rig.database, versionedEvents(t, textversionstest.WriteIssue(t, rig.database, broker, 1), 3), fill.Wake)

		requireResetAnsweredOK(t, postReset(t, rig.handler, nil))

		textversionstest.SeedProject(t, rig.database)
		written := textversionstest.WriteIssue(t, rig.database, broker, 1)
		if written[0].ID != 1 || written[0].Versions != 1 {
			t.Fatalf("the new log's first event is %+v, want event 1 starting one version", written[0])
		}
		textversionstest.AwaitRows(t, rig.database, []int64{1}, fill.Wake)
	})

	// The Legion facts consumer, started before the reset on the shared horizon, computes the
	// facts of an issue whose Legion phase work an event after the reset gives it.
	t.Run("legionfacts_consumer", func(t *testing.T) {
		rig := newResetRig(t, testServerOptions{})
		wake := startFactsConsumerOn(t, rig)
		awaitPhaseWorkFacts(t, rig, wake, "FACT")
		if head := eventHead(t, rig.database); head < 3 {
			t.Fatalf("the log stands at event %d before the reset, want past 3", head)
		}

		requireResetAnsweredOK(t, postReset(t, rig.handler, nil))

		awaitPhaseWorkFacts(t, rig, wake, "FACT")
	})

	// The suggestion outcome sweep, started before the reset on the shared horizon, has its cursor
	// past event 3; after the reset the same sweep reads the new log from its first event, so its
	// cursor comes to the new log's head. It runs the server's loop (runSuggestionOutcomeSweep)
	// with no gap between its passes and no wait for a page to settle (suggestionSweepAtOnce), so
	// each wake the test gives it is a pass.
	t.Run("suggestion_outcome_sweep", func(t *testing.T) {
		rig := newResetRig(t, testServerOptions{})
		wake := make(chan struct{}, 1)
		runSweep(t, func(ctx context.Context) {
			runSuggestionOutcomeSweep(ctx, rig.database.Pool, rig.served.horizon(), wake, suggestionSweepAtOnce)
		})
		issue := createPlainIssue(t, rig.handler, "SWEE")
		renameIssue(t, rig.handler, issue, "Renamed before the reset")
		awaitSweepCursor(t, rig.database, wake, eventHead(t, rig.database))

		requireResetAnsweredOK(t, postReset(t, rig.handler, nil))

		createPlainIssue(t, rig.handler, "SWEE")
		awaitSweepCursor(t, rig.database, wake, eventHead(t, rig.database))
	})

	// The decisions step, registered with the reset and caught up past event 3 before it, applies
	// the new log's event 1, an ask.answered of the release before, on its next Tick, though the
	// log has by then climbed past the mark it held: the ask's node holds the answer, stated under
	// event 1.
	t.Run("decision_step", func(t *testing.T) {
		rig := newResetRig(t, testServerOptions{})
		step := docs.NewDecisionStep(rig.database, resetHookCommit, nil)
		rig.served.deps.TestHooks.Resetters.Register("decision_step", step)
		ctx := testwait.Context(t)
		issue := createPlainIssue(t, rig.handler, "DECI")
		for index := range 4 {
			renameIssue(t, rig.handler, issue, fmt.Sprintf("Renamed before the reset %d", index))
		}
		mark := eventHead(t, rig.database)
		if err := step.Tick(ctx); err != nil {
			t.Fatalf("the step's tick before the reset: %v", err)
		}

		requireResetAnsweredOK(t, postReset(t, rig.handler, nil))

		project := seedIssueWithoutEvents(t, rig.database, "DECI")
		var ask string
		if err := rig.database.Pool.QueryRow(ctx, `
			insert into asks (issue_key, author, question) values ($1, '{"kind":"user","id":"alice"}', 'Ship it?')
			returning id::text`, project).Scan(&ask); err != nil {
			t.Fatalf("seed the ask: %v", err)
		}
		if _, err := graphcensus.BackfillAsks(ctx, rig.database); err != nil {
			t.Fatalf("state the ask on its node: %v", err)
		}
		answered := answerAskAsThePreviousBuild(t, rig.database, project, ask)
		if answered != 1 {
			t.Fatalf("the ask.answered is event %d, want the new log's first", answered)
		}
		for eventHead(t, rig.database) <= mark {
			appendAsThePreviousBuild(t, rig.database, project, "issue.updated", resetAlice, nil)
		}
		if err := step.Tick(ctx); err != nil {
			t.Fatalf("the step's tick after the reset: %v", err)
		}
		var state string
		var event int64
		if err := rig.database.Pool.QueryRow(ctx, `
			select to_id, source_event from graph_tuples
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4
			order by seq desc limit 1`, graphstore.KindAsk, ask, graphstore.TupleAnswerState, graphstore.KindValue).Scan(&state, &event); err != nil {
			t.Fatalf("read the ask's answer state: %v", err)
		}
		if state != asks.StateAnswered || event != answered {
			t.Fatalf("the ask's node holds the answer state %q under event %d, want %q under event %d", state, event, asks.StateAnswered, answered)
		}
	})
}

// answerAskAsThePreviousBuild answers ask on issue yes as the answer route of the release before
// does: the asks row and its ask.answered, and nothing stated on the node, which only the
// decisions step's catch-up then states. It answers the event's id.
func answerAskAsThePreviousBuild(t *testing.T, database *store.Store, issue, ask string) int64 {
	t.Helper()
	return appendAsThePreviousBuild(t, database, issue, "ask.answered", resetAlice, func(ctx context.Context, tx pgx.Tx) any {
		answer, err := json.Marshal(model.AskAnswer{User: resetAlice.ID, Selected: []string{"yes"}, At: time.Now().UTC()})
		if err != nil {
			t.Fatalf("encode the answer: %v", err)
		}
		if _, err := tx.Exec(ctx, `update asks set state = 'answered', answer = $2 where id = $1::uuid`, ask, answer); err != nil {
			t.Fatalf("answer the ask: %v", err)
		}
		read, err := docs.ScanAsk(tx.QueryRow(ctx, `select `+docs.AskColumns+` from asks a where a.id = $1::uuid`, ask))
		if err != nil {
			t.Fatalf("read the answered ask: %v", err)
		}
		return model.AskAnsweredEventPayload{AskEventPayload: model.NewAskEventPayload(read, model.ReferenceChanges{})}
	})
}

// startKeywordFillOn runs the keyword fill (textversions.Run) on rig's database and its shared
// horizon, as the server runs it, until the test ends.
func startKeywordFillOn(t *testing.T, rig resetRig) *textversionstest.Fill {
	t.Helper()
	serving := make(chan struct{})
	close(serving)
	config := textversions.Config{
		Leases:  reserveKeywordFillLeases(t, rig.database.Pool),
		Horizon: rig.served.horizon(),
		Latency: sessionanswers.NewLatency(time.Now),
		Serving: serving,
	}
	return textversionstest.StartFill(t, func(ctx context.Context, wake <-chan struct{}, logger *slog.Logger) error {
		config.Events, config.Logger = wake, logger
		return textversions.Run(ctx, config)
	})
}

// versionedEvents is the ids of written that each start one version, which must reach past least.
func versionedEvents(t *testing.T, written []textversionstest.Written, least int64) []int64 {
	t.Helper()
	var ids []int64
	for _, event := range written {
		if event.Versions == 1 {
			ids = append(ids, event.ID)
		}
	}
	if len(ids) == 0 || ids[len(ids)-1] < least {
		t.Fatalf("the written events %+v start no version past event %d", written, least)
	}
	return ids
}

// startFactsConsumerOn runs the Legion facts consumer (legionfacts.Run) on rig's database and its
// shared horizon, as the server runs it, until the test ends, and answers its events wake.
func startFactsConsumerOn(t *testing.T, rig resetRig) chan struct{} {
	t.Helper()
	wake := make(chan struct{}, 1)
	leases := storetest.Leases(t, rig.database.Pool)
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		legionfacts.Run(ctx, legionfacts.Deps{
			Pool: rig.database.Pool, Build: boardFactsBuild, Horizon: rig.served.horizon(), Leases: leases, Events: wake,
		})
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the facts consumer to stop", stopped)
	})
	return wake
}

// awaitPhaseWorkFacts creates project and an issue in it through the API, names the project's
// Legion daemon, writes an event of an implementer session titled for the issue, which gives the
// issue Legion phase work (legion.RoleSessionWorks), and waits, waking the consumer, until the
// issue's facts row is written.
func awaitPhaseWorkFacts(t *testing.T, rig resetRig, wake chan struct{}, project string) {
	t.Helper()
	issue := createPlainIssue(t, rig.handler, project)
	nameLegionDaemon(t, rig.handler, project, "http://legion-"+strings.ToLower(project)+".internal:13370")
	if _, err := rig.database.Pool.Exec(t.Context(), `
		with moved as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, last_seq, 'comment.created', $2::jsonb, '{}'::jsonb, false from moved`, issue, legiontest.SessionActor("implementer", issue)); err != nil {
		t.Fatalf("write the implementer's event on %s: %v", issue, err)
	}
	testwait.Until(t, "the facts row of "+issue, func() (bool, bool) {
		signal(wake)
		var held bool
		if err := rig.database.Pool.QueryRow(t.Context(), `select exists (select 1 from issue_facts where issue_key = $1)`, issue).Scan(&held); err != nil {
			t.Fatalf("read the facts of %s: %v", issue, err)
		}
		return held, held
	})
}

// suggestionSweepAtOnce is the suggestion sweep's schedule for a test that wakes it itself: the
// server's page, with no gap between two passes and no page held back to settle, on the real
// clock, so each wake is a pass that reads to the safe horizon.
var suggestionSweepAtOnce = suggestionSchedule{page: suggestionOutcomePage}

// awaitSweepCursor waits, waking the suggestion outcome sweep, until its cursor stands at head.
func awaitSweepCursor(t *testing.T, database *store.Store, wake chan struct{}, head int64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the suggestion outcome sweep's cursor to stand at the log's head, %d", head), func() (string, bool) {
		signal(wake)
		var cursor *int64
		if err := database.Pool.QueryRow(t.Context(), `select event_id from suggestion_outcome_cursor`).Scan(&cursor); err != nil {
			t.Fatalf("read the sweep's cursor: %v", err)
		}
		if cursor == nil {
			return "no cursor", false
		}
		return fmt.Sprintf("cursor %d", *cursor), *cursor == head
	})
}

// awaitHubChangeCursor waits until hub's running generation stands at seq in the delivery change
// log.
func awaitHubChangeCursor(t *testing.T, hub *deliveryHub, seq int64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the hub's change cursor to reach %d", seq), func() (int64, bool) {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		if hub.generation == nil {
			return -1, false
		}
		return hub.generation.change.Seq, hub.generation.change.Seq >= seq
	})
}

// callerLine is the line of the call to it, in its caller's file.
func callerLine() int {
	_, _, line, _ := runtime.Caller(1)
	return line
}

// The reset checks, at its end, that it reset every horizon the process made on its store, each
// of which a reader of the event log reads through. On a server running every reader of
// TestResetHookReadersStartedBeforeItReadTheFirstEventAfterIt, the horizons made on its store are
// the three the server makes: the shared one (the relay, the keyword fill, the facts consumer and
// the suggestion sweep read through it), the block index's and the decisions step's; a reset
// advances each one's generation. A horizon the test makes on the store itself, which no reset
// touches, makes the reset answer 500 TEST_HOOK_FAILED naming the test's line. The negative
// control is a decisions step whose ResetForTest leaves its horizon, and the reset fails naming
// docs/decision_step.go's line.
func TestResetHookAdvancesEveryHorizonTheProcessMade(t *testing.T) {
	// Not parallel: the reset closes the process's one test gate (testgate.Close), which waits for
	// every gated pass inside it, so it may not run beside a parallel test that holds one open.
	rig := newResetRig(t, testServerOptions{})
	ctx := testwait.Context(t)
	step := docs.NewDecisionStep(rig.database, resetHookCommit, nil)
	rig.served.deps.TestHooks.Resetters.Register("decision_step", step)
	fill := startKeywordFillOn(t, rig)
	facts := startFactsConsumerOn(t, rig)
	sweep := make(chan struct{}, 1)
	runSweep(t, func(ctx context.Context) {
		runSuggestionOutcomeSweep(ctx, rig.database.Pool, rig.served.horizon(), sweep, suggestionSweepAtOnce)
	})
	createPlainIssue(t, rig.handler, "HORI")
	fill.Wake()
	signal(facts)
	signal(sweep)
	if err := step.Tick(ctx); err != nil {
		t.Fatalf("the decisions step's tick: %v", err)
	}
	windowOwedOwners(t, rig.deps)

	marks := rig.served.horizonMarks()
	sites := make([]string, 0, len(marks))
	for _, mark := range marks {
		file, _, _ := strings.Cut(mark.site, ":")
		sites = append(sites, file)
	}
	slices.Sort(sites)
	if want := []string{"api/event_stream_relay.go", "docs/block_index_roll.go", "docs/decision_step.go"}; !slices.Equal(sites, want) {
		t.Fatalf("the horizons made on the server's store were made in %q, want one in each of %q", sites, want)
	}

	requireResetAnsweredOK(t, postReset(t, rig.handler, nil))

	for _, mark := range marks {
		if got := mark.horizon.Generation(); got <= mark.generation {
			t.Errorf("the horizon made at %s stands at generation %d after the reset, want above %d", mark.site, got, mark.generation)
		}
	}
	own, line := events.NewHorizon(rig.database.Pool), callerLine()
	requireResetFailed(t, postReset(t, rig.handler, nil), "api/test_hooks_reset_test.go:"+strconv.Itoa(line))
	runtime.KeepAlive(own)
}

// gateProbe is a registered component that records, at each of its ResetForTest calls, whether
// the process's test gate was closed then (testGateClosed), and fails each with fail when it is
// set.
type gateProbe struct {
	mu     sync.Mutex
	closed []bool
	fail   error
}

func (p *gateProbe) ResetForTest(context.Context) error {
	closed := testGateClosed()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = append(p.closed, closed)
	return p.fail
}

// failWith has each later ResetForTest call fail with err, or none when it is nil.
func (p *gateProbe) failWith(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.fail = err
}

// calls is whether the gate was closed at each ResetForTest call so far.
func (p *gateProbe) calls() []bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.closed)
}

// testGateClosed answers whether the process's test gate is closed now: an Enter of its own either
// passes the gate, which is then open, or is held at it, where the gate's waiters name it.
func testGateClosed() bool {
	const label = "the registry's gate probe"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan struct{})
	go func() {
		_, leave := testgate.Enter(ctx, label)
		leave()
		close(entered)
	}()
	for {
		select {
		case <-entered:
			return false
		default:
		}
		if slices.Contains(testgate.Waiters(), label) {
			cancel()
			<-entered
			return true
		}
		runtime.Gosched()
	}
}

// requireGateOpen fails t unless a pass enters the process's test gate, which only an open gate
// lets it do.
func requireGateOpen(t *testing.T, after string) {
	t.Helper()
	testwait.Returns(t, "a pass to enter the test gate "+after, func() {
		_, leave := testgate.Enter(testwait.Context(t), "a pass after the reset")
		leave()
	})
}

// Each registered component of each process of this build is reset exactly once by a reset, while
// that process's test gate is closed, and the gate is open once the reset has answered. A
// component whose ResetForTest fails makes the reset answer 500 TEST_HOOK_FAILED naming it, with
// the gate open afterwards; a reset whose transaction fails resets no component, and leaves the
// gate open. Not parallel: it reads the process's one test gate, which the resets beside it would
// close.
func TestResetHookResetsEveryRegisteredResetter(t *testing.T) {
	// Not parallel: the reset closes the process's one test gate (testgate.Close), which waits for
	// every gated pass inside it, so it may not run beside a parallel test that holds one open.
	rig := newResetRig(t, testServerOptions{})
	peer := secondResetProcess(t, rig.database)
	here, there := &gateProbe{}, &gateProbe{}
	rig.served.deps.TestHooks.Resetters.Register("probe", here)
	peer.served.deps.TestHooks.Resetters.Register("probe", there)

	requireResetAnsweredOK(t, postReset(t, rig.handler, nil))
	for process, probe := range map[string]*gateProbe{"this process": here, "the peer": there} {
		if calls := probe.calls(); !slices.Equal(calls, []bool{true}) {
			t.Errorf("%s's component was reset with the gate closed at each call: %v, want once, closed", process, calls)
		}
	}
	requireGateOpen(t, "after a reset")

	here.failWith(errors.New("the probe refuses"))
	requireResetFailed(t, postReset(t, rig.handler, nil), "reset probe: the probe refuses")
	requireGateOpen(t, "after a reset whose component failed")
	here.failWith(nil)

	rig.served.hooks.resetFailAfter.Store(true)
	requireResetFailed(t, postReset(t, rig.handler, nil))
	rig.served.hooks.resetFailAfter.Store(false)
	if hereCalls, thereCalls := len(here.calls()), len(there.calls()); hereCalls != 2 || thereCalls != 2 {
		t.Errorf("after a reset whose transaction failed the components were reset %d times here and %d there, want 2 each, as before it", hereCalls, thereCalls)
	}
	requireGateOpen(t, "after a reset whose transaction failed")
}

// heldLeasedPass is a leased pass (duty.Exclusive) a test holds running: inside closes once it
// runs, and it waits there until release.
type heldLeasedPass struct {
	inside   chan struct{}
	release  func()
	returned chan struct{}
}

// startHeldLeasedPass runs a pass under the lease name on leases on a goroutine of its own, held
// until release; the test's end releases it and waits for it to return.
func startHeldLeasedPass(t *testing.T, leases duty.Leases, name string) *heldLeasedPass {
	t.Helper()
	held := &heldLeasedPass{inside: make(chan struct{}), returned: make(chan struct{})}
	proceed := make(chan struct{})
	held.release = sync.OnceFunc(func() { close(proceed) })
	go func() {
		defer close(held.returned)
		duty.Exclusive(context.Background(), nil, leases, name, time.Time{}, 0, func(context.Context) {
			close(held.inside)
			<-proceed
		})
	}()
	t.Cleanup(func() {
		held.release()
		testwait.Receive(t, "the held pass of "+name+" to return", held.returned)
	})
	testwait.Receive(t, "the pass of "+name+" to run", held.inside)
	return held
}

// awaitGateWaitingOn waits until the reset whose answer comes on answered waits at its gate for
// the pass of lease name (testgate.WaitingOn), failing at once should the reset answer first.
func awaitGateWaitingOn(t *testing.T, answered <-chan *httptest.ResponseRecorder, name string) {
	t.Helper()
	testwait.Until(t, "the reset's gate to wait for the pass of "+name, func() ([]string, bool) {
		select {
		case response := <-answered:
			t.Fatalf("the reset answered %d %s while the pass of %s ran", response.Code, response.Body.String(), name)
		default:
		}
		waiting := testgate.WaitingOn()
		return waiting, slices.Contains(waiting, name)
	})
}

// A reset waits for the leased passes running as it begins, at its gate, before its transaction:
// one held past the gate's bound (testHookTimeout, on the server's clock, a fake the test moves to
// it) makes the reset answer 500 TEST_HOOK_FAILED naming its lease, with the gate open afterwards
// and the database as it was; one the test lets go once the gate names its lease lets the reset
// succeed. A leased loop whose tick falls while the reset's transaction runs starts its pass only
// once the reset has reset every registered component, which a recording component shows. Not
// parallel: it holds a pass inside the process's one test gate, at which the resets beside it
// would wait.
func TestResetHookWaitsForARunningLeasedPass(t *testing.T) {
	// Not parallel: the reset closes the process's one test gate (testgate.Close), which waits for
	// every gated pass inside it, so it may not run beside a parallel test that holds one open.
	fake := clocktest.New(time.Now())
	rig := newResetRig(t, testServerOptions{clock: fake})
	leases := storetest.Leases(t, rig.database.Pool)
	kept := createPlainIssue(t, rig.handler, "LEAS")

	t.Run("held past the gate's bound", func(t *testing.T) {
		const name = "reset-test-held-past-the-bound"
		pass := startHeldLeasedPass(t, leases, name)
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- sendReset(rig.handler) }()
		awaitGateWaitingOn(t, answered, name)
		fake.Advance(testHookTimeout)
		// The answer names the lease quoted, as the gate quotes it, inside its JSON string.
		requireResetFailed(t, testwait.Receive(t, "the reset's answer at its gate's bound", answered), `\"`+name+`\"`)
		testwait.Returns(t, "a pass of another lease once the reset reached its bound", func() {
			if !duty.Exclusive(testwait.Context(t), nil, leases, "reset-test-after-the-bound", time.Time{}, 0, func(context.Context) {}) {
				t.Error("a pass of another lease did not run once the reset reached its gate's bound")
			}
		})
		if issue := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+kept, nil, "alice"); issue.Code != http.StatusOK {
			t.Errorf("%s after the reset that reached its bound: status=%d, want it kept", kept, issue.Code)
		}
		pass.release()
	})

	t.Run("let go while the gate waits", func(t *testing.T) {
		const name = "reset-test-let-go"
		pass := startHeldLeasedPass(t, leases, name)
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- sendReset(rig.handler) }()
		awaitGateWaitingOn(t, answered, name)
		pass.release()
		requireResetAnsweredOK(t, testwait.Receive(t, "the reset's answer once the pass ended", answered))
	})

	t.Run("a tick during the reset", func(t *testing.T) {
		const name = "reset-test-tick-during"
		var mu sync.Mutex
		var order []string
		note := func(what string) {
			mu.Lock()
			order = append(order, what)
			mu.Unlock()
		}
		rig.served.deps.TestHooks.Resetters.Register("order", resetterFunc(func(context.Context) error {
			note("reset")
			return nil
		}))
		createPlainIssue(t, rig.handler, "TICK")
		blocker := holdTableLock(t, rig.database, "issues")
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- sendReset(rig.handler) }()
		awaitResetWaitingFor(t, rig.database, answered, "issues")
		ran := make(chan struct{})
		loopCtx, stop := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			duty.RunLeased(loopCtx, leases, name, time.Hour, duty.TickAtStart, func(context.Context) {
				note("pass")
				close(ran)
			})
		}()
		t.Cleanup(func() {
			stop()
			testwait.Receive(t, "the leased loop to return", done)
		})
		testwait.Until(t, "the loop's tick to be held at the gate", func() ([]string, bool) {
			waiters := testgate.Waiters()
			return waiters, slices.Contains(waiters, name)
		})
		if err := blocker.Rollback(t.Context()); err != nil {
			t.Fatalf("let go of issues: %v", err)
		}
		requireResetAnsweredOK(t, testwait.Receive(t, "the reset's answer", answered))
		testwait.Receive(t, "the loop's pass to run once the reset opened the gate", ran)
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(order, []string{"reset", "pass"}) {
			t.Errorf("the reset's component and the loop's pass ran in the order %q, want the reset first", order)
		}
	})
}

// resetterFunc is a function as a registered component.
type resetterFunc func(ctx context.Context) error

func (f resetterFunc) ResetForTest(ctx context.Context) error { return f(ctx) }

// A client that gives up while the reset's transaction waits for a lock cancels the transaction's
// statement, which takes every lock the transaction held with it and ends no other session: the
// reset answers at once, with a failure, the session holding the lock is still there, and once it
// lets go the next reset succeeds. The clean-up runs on a context of its own, so the cancelled
// reset released the block-index fence and the test gate it held: the block-index loop, a leased
// pass through the gate, indexes the new log's events after the next reset.
func TestResetHookCancelledClientReleasesLocksForNextReset(t *testing.T) {
	// Not parallel: the reset closes the process's one test gate (testgate.Close), which waits for
	// every gated pass inside it, so it may not run beside a parallel test that holds one open.
	rig := newResetRig(t, testServerOptions{})
	loop := startBlockIndexLoop(t, rig.deps.Docs.(*docs.Service), rig.database)
	createPlainIssue(t, rig.handler, "CANC")
	blocker := holdTableLock(t, rig.database, "issues")
	client, giveUp := context.WithCancel(context.Background())
	defer giveUp()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- sendResetOn(client, rig.handler) }()
	awaitResetWaitingFor(t, rig.database, answered, "issues")

	giveUp()
	if response := testwait.Receive(t, "the cancelled reset's answer", answered); response.Code == http.StatusOK {
		t.Fatalf("a reset whose client gave up answered %d %s, want a failure", response.Code, response.Body.String())
	}
	if _, err := blocker.Exec(t.Context(), `select 1`); err != nil {
		t.Fatalf("the session holding issues after the cancelled reset: %v, want it alive", err)
	}
	if err := blocker.Rollback(t.Context()); err != nil {
		t.Fatalf("let go of issues: %v", err)
	}

	requireResetAnsweredOK(t, postReset(t, rig.handler, nil))
	createPlainIssue(t, rig.handler, "CANC")
	head := eventHead(t, rig.database)
	loop.tickUntil(t, fmt.Sprintf("the block-index loop to read the new log through event %d", head), func() (string, bool) {
		cursor := blockIndexCursor(t, rig.database)
		return fmt.Sprintf("cursor %d", cursor), cursor >= head
	})
}

// The same on two processes: while the reset's transaction waits, the peer holds its block-index
// fence and its test gate for it; the client that gives up then still has the peer released, on
// the clean-up's own context, before the reset answers; and after the next reset, the peer's
// block-index loop indexes the new log's events.
func TestResetHookCancelledClientReleasesPeerBlockIndexHold(t *testing.T) {
	// Not parallel: the reset closes the process's one test gate (testgate.Close), which waits for
	// every gated pass inside it, so it may not run beside a parallel test that holds one open.
	rig := newResetRig(t, testServerOptions{})
	peer := secondResetProcess(t, rig.database)
	loop := startBlockIndexLoop(t, peer.documents, peer.database)
	createPlainIssue(t, rig.handler, "CANC")
	blocker := holdTableLock(t, rig.database, "issues")
	client, giveUp := context.WithCancel(context.Background())
	defer giveUp()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- sendResetOn(client, rig.handler) }()
	awaitResetWaitingFor(t, rig.database, answered, "issues")
	requireOneResetHold(t, peer.served, "while the reset's transaction waits,")

	giveUp()
	if response := testwait.Receive(t, "the cancelled reset's answer", answered); response.Code == http.StatusOK {
		t.Fatalf("a reset whose client gave up answered %d %s, want a failure", response.Code, response.Body.String())
	}
	if holds := resetHolds(peer.served); len(holds) != 0 {
		t.Fatalf("the peer still holds %d resets' holds once the cancelled reset answered, want none", len(holds))
	}
	if err := blocker.Rollback(t.Context()); err != nil {
		t.Fatalf("let go of issues: %v", err)
	}

	requireResetAnsweredOK(t, postReset(t, rig.handler, nil))
	createPlainIssue(t, rig.handler, "CANC")
	head := eventHead(t, rig.database)
	loop.tickUntil(t, fmt.Sprintf("the peer's block-index loop to read the new log through event %d", head), func() (string, bool) {
		cursor := blockIndexCursor(t, rig.database)
		return fmt.Sprintf("cursor %d", cursor), cursor >= head
	})
}
