package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/bootwork"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func imageFixtureExec(t *testing.T, db *store.Store, sql string) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), sql, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func settleImageFixture(t *testing.T, db *store.Store) (string, bool) {
	t.Helper()
	var perKind bool
	if err := db.Pool.QueryRow(t.Context(), `select exists (select from pg_attribute where attrelid = 'meaning_vectors'::regclass and attname = 'document_bits' and not attisdropped)`).Scan(&perKind); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Pool.Query(t.Context(), `select key, meaning_vectors_partition_name(key) from projects order by key`)
	if err != nil {
		t.Fatal(err)
	}
	type partition struct{ project, table string }
	parts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (partition, error) {
		var p partition
		err := row.Scan(&p.project, &p.table)
		return p, err
	})
	if err != nil || len(parts) == 0 {
		t.Fatalf("project partitions: %v, %v", parts, err)
	}
	for _, p := range parts {
		imageFixtureExec(t, db, fmt.Sprintf("create table public.%s partition of public.meaning_vectors for values in ('%s')", pgx.Identifier{p.table}.Sanitize(), p.project))
		if perKind {
			for _, kind := range []struct{ key, expression string }{
				{"issue", "embedding_prefix halfvec_cosine_ops) where kind = 'issue'"},
				{"ask", "embedding_prefix halfvec_cosine_ops) where kind = 'ask_part'"},
				{"message", "embedding_prefix halfvec_cosine_ops) where kind = 'message_block'"},
				{"document", "document_bits bit_hamming_ops)"},
				{"comment", "comment_bits bit_hamming_ops)"},
			} {
				imageFixtureExec(t, db, fmt.Sprintf("create index %s on public.%s using hnsw (%s", pgx.Identifier{p.table + "_" + kind.key + "_hnsw"}.Sanitize(), pgx.Identifier{p.table}.Sanitize(), kind.expression))
			}
		} else {
			imageFixtureExec(t, db, fmt.Sprintf("create index %s on public.%s using hnsw (embedding_prefix halfvec_cosine_ops)", pgx.Identifier{p.table + "_hnsw"}.Sanitize(), pgx.Identifier{p.table}.Sanitize()))
		}
	}
	imageFixtureExec(t, db, `create index search_items_kind_written_at on search_items (kind, written_at desc, id);
drop index if exists embeddings_cosine;
drop index if exists user_threads_unread;
drop index if exists user_threads_dismissed;
update meaning_vectors_fill set done = true, paused = false;
update search_word_projects set listed = false;
update search_items_bm25_terms_fill set done = true;`)
	search := "search"
	if perKind {
		search = "project_key, kind, search"
	}
	imageFixtureExec(t, db, "create index search_items_search on search_items using gin ("+search+") with (fastupdate = off)")
	var config string
	if err := db.Pool.QueryRow(t.Context(), "select quote_literal(search_items_bm25_config()::text)").Scan(&config); err != nil {
		t.Fatal(err)
	}
	for _, index := range []struct{ name, expression, predicate string }{
		{"search_items_name_bm25_issue", "name", " where kind = 'issue' and name <> ''"},
		{"search_items_name_bm25_document", "name", " where kind = 'document' and name <> ''"},
		{"search_items_name_bm25", "(name || '')", " where name <> ''"},
		{"search_items_bm25_ask", "text", " where kind = 'ask'"},
		{"search_items_bm25_message", "text", " where kind = 'message'"},
		{"search_items_bm25_issue", "text", " where kind = 'issue'"},
		{"search_items_bm25_comment", "text", " where kind = 'comment'"},
		{"search_items_bm25_document", "text", " where kind = 'document'"},
		{"search_items_bm25", "(text || '')", ""},
	} {
		imageFixtureExec(t, db, "create index "+index.name+" on search_items using bm25 ("+index.expression+") with (text_config = "+config+")"+index.predicate)
	}
	if perKind {
		imageFixtureExec(t, db, `create index search_items_project_kind_author on search_items (project_key, kind, ((author ->> 'id'::text)));
create index search_items_project_kind_written_at on search_items (project_key, kind, written_at);
create index search_items_project_kind_issue_key on search_items (project_key, kind, issue_key);`)
		refreshImageFixtureResidency(t, db)
	}
	return parts[0].table, perKind
}

func refreshImageFixtureResidency(t *testing.T, db *store.Store) {
	t.Helper()
	imageFixtureExec(t, db, `truncate meaning_vectors_residency, meaning_vectors_residency_epochs;
insert into meaning_vectors_residency_epochs values (true, '10000000-0000-4000-8000-000000000001', pg_postmaster_start_time());
insert into meaning_vectors_residency (partition_oid, partition_filenode, graph_oid, graph_filenode, epoch, read_at)
select c.oid, pg_relation_filenode(c.oid), x.oid, pg_relation_filenode(x.oid), e.epoch, clock_timestamp()
from pg_inherits h join pg_class c on c.oid = h.inhrelid
join pg_index i on i.indrelid = c.oid join pg_class x on x.oid = i.indexrelid
join pg_am a on a.oid = x.relam and a.amname = 'hnsw'
cross join meaning_vectors_residency_epochs e where h.inhparent = 'meaning_vectors'::regclass;`)
}

func TestImageSeedFinishTargetSchemasWaitAndRefuseEachOwedItem(t *testing.T) {
	for _, commit := range fillCompatibilityServers(t) {
		t.Run(commit, func(t *testing.T) {
			db := openFillCompatibilityDatabase(t, commit)
			partition, perKind := settleImageFixture(t, db)
			for _, work := range bootwork.Works {
				if imageReplacesBootWork(work.Name) {
					continue
				}
				if _, err := work.Owed(t.Context(), db.Pool); err != nil {
					t.Fatalf("compiled boot work %s cannot read target %s: %v", work.Name, commit, err)
				}
			}
			graph := partition + "_hnsw"
			if perKind {
				graph = partition + "_issue_hnsw"
			}
			for _, work := range imageSeedWorks {
				t.Run(work.name, func(t *testing.T) {
					var breakSQL, repairSQL, named string
					switch work.name {
					case "meaning_vectors_fill":
						breakSQL, repairSQL, named = "update meaning_vectors_fill set done = false", "update meaning_vectors_fill set done = true", "meaning_vectors_fill"
					case owedIndexesWork.name:
						breakSQL = "drop index if exists events_owed_fixture; " + declarationsTableSQL + "; insert into index_build_declarations values (1, 'public', 'events', 'events_owed_fixture', false, now()) on conflict do nothing"
						repairSQL, named = "create index events_owed_fixture on events (seq)", "public.events_owed_fixture on events is missing"
					case "meaning_vectors":
						breakSQL = "update pg_index set indisvalid = false where indexrelid = '" + graph + "'::regclass"
						repairSQL = "update pg_index set indisvalid = true where indexrelid = '" + graph + "'::regclass"
						named = graph
					case "meaning_vectors_residency":
						if !perKind {
							var logged strings.Builder
							fin := seedFinisher{lg: log.New(&logged, "", 0)}
							owed, err := fin.imageWorkOwed(t.Context(), db.Pool, work)
							if err != nil || owed != "" || !strings.Contains(logged.String(), "is absent") {
								t.Fatalf("absent residency: %q, %v, %s", owed, err, &logged)
							}
							return
						}
						breakSQL = "update meaning_vectors_residency_epochs set server_started = pg_postmaster_start_time() - interval '1 day'"
						repairSQL = "update meaning_vectors_residency_epochs set server_started = pg_postmaster_start_time()"
						named = "residency"
					case "search_indexes":
						breakSQL = "update pg_index set indisvalid = false where indexrelid = 'search_items_search'::regclass"
						repairSQL = "update pg_index set indisvalid = true where indexrelid = 'search_items_search'::regclass"
						named = "search_items_search"
					case "index_retirement":
						breakSQL = "create index user_threads_unread on user_threads (login)"
						repairSQL, named = "drop index user_threads_unread", "user_threads_unread"
					case "search_word_counts":
						breakSQL = "insert into search_word_projects (project_key, listed) select key, true from projects on conflict (project_key) do update set listed = true"
						repairSQL, named = "update search_word_projects set listed = false", "search word counts walk finished"
					case "search_items_bm25_terms_fill":
						breakSQL, repairSQL, named = "update search_items_bm25_terms_fill set done = false", "update search_items_bm25_terms_fill set done = true", "BM25 count fill finished"
					case tableCopiesWork.name:
						breakSQL = tableCopiesSQL + `; insert into table_copies (copy, place) values ('graph_stores', '{"phase": "compare facts"}') on conflict (copy) do update set place = excluded.place, proved_at = null`
						repairSQL, named = "update table_copies set proved_at = now()", "graph_stores, which is at compare facts"
					default:
						t.Fatalf("no owed control for %s", work.name)
					}
					for _, settles := range []bool{false, true} {
						imageFixtureExec(t, db, breakSQL)
						clock := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
						fin := seedFinisher{timeout: 4 * time.Second, poll: 2 * time.Second,
							now: func() time.Time { return clock }, lg: log.New(io.Discard, "", 0),
							sleep: func(_ context.Context, d time.Duration) bool {
								clock = clock.Add(d)
								if settles {
									imageFixtureExec(t, db, repairSQL)
								}
								return true
							}}
						err := fin.waitImageWork(t.Context(), db.Pool, work)
						if settles {
							if err != nil {
								t.Fatalf("settled control: %v", err)
							}
						} else {
							if err == nil || !strings.Contains(err.Error(), named) || !strings.Contains(err.Error(), "4 s") {
								t.Fatalf("owed control wanted %s: %v", named, err)
							}
							imageFixtureExec(t, db, repairSQL)
						}
					}
				})
			}
		})
	}
}

// declarationsTableSQL makes the table as Dispatch's migration runner makes it (store/index_builds.go), where the server
// that migrated the database is older than the table.
const declarationsTableSQL = `create table if not exists public.index_build_declarations (
	version bigint not null,
	schema text not null,
	table_name text not null,
	index_name text not null,
	unique_build boolean not null default false,
	owed_since timestamptz not null,
	primary key (schema, index_name)
)`

// tableCopiesSQL makes the table as Dispatch's migration 20270101054000 makes it, where the server that migrated the
// database is older than the table.
const tableCopiesSQL = `create table if not exists public.table_copies (
	copy text primary key,
	place jsonb not null default '{}',
	copy_started_at timestamptz,
	copied_at timestamptz,
	compare_started_at timestamptz,
	compared_at timestamptz,
	proved_at timestamptz,
	counts jsonb not null default '{}'
)`

func TestTheWaitForTableCopiesEndsAtTheProofOfEach(t *testing.T) {
	db := storetest.Open(t)
	var logged strings.Builder
	fin := seedFinisher{lg: log.New(&logged, "", 0)}
	owed := func(change string) string {
		t.Helper()
		imageFixtureExec(t, db, change)
		says, err := fin.imageWorkOwed(t.Context(), db.Pool, tableCopiesWork)
		if err != nil {
			t.Fatal(err)
		}
		return says
	}
	if says := owed("drop table if exists table_copy_open, table_copies"); says != "" || !strings.Contains(logged.String(), "no public.table_copies") {
		t.Errorf("a server with no copies to make owes %q and logs %q, want no wait and the absent table named", says, &logged)
	}
	if says := owed(tableCopiesSQL); says != "" {
		t.Errorf("a server whose migrations declared no copy owes %q, want nothing", says)
	}
	const unproved = "no proof stands of the copy of graph_stores, which is at "
	for _, step := range []struct{ change, want string }{
		{"insert into table_copies (copy) values ('graph_stores')", unproved + "its start"},
		{`update table_copies set place = '{"round": 1, "phase": "compare facts"}', copied_at = now()`, unproved + "compare facts"},
		{`update table_copies set place = '{"round": 1, "phase": "await older"}', compared_at = now()`, unproved + "await older"},
		{"update table_copies set proved_at = now()", ""},
		{"insert into table_copies (copy, proved_at) values ('later', null)", "no proof stands of the copy of later, which is at its start"},
	} {
		if says := owed(step.change); says != step.want {
			t.Errorf("after %s the wait reads %q, want %q", step.change, says, step.want)
		}
	}
}

func TestTheWaitForDeclaredIndexesReadsTheCatalog(t *testing.T) {
	db := storetest.Open(t)
	var logged strings.Builder
	fin := seedFinisher{lg: log.New(&logged, "", 0)}
	wantOwed := func(state, want string) {
		t.Helper()
		owed, err := fin.imageWorkOwed(t.Context(), db.Pool, owedIndexesWork)
		if err != nil || owed != want {
			t.Fatalf("%s: owed %q, %v, want %q", state, owed, err, want)
		}
	}

	imageFixtureExec(t, db, "drop table if exists public.index_build_declarations")
	wantOwed("no table", "")
	if !strings.Contains(logged.String(), "owed_indexes is absent: no public.index_build_declarations") {
		t.Fatalf("the log does not say that the table is absent: %s", &logged)
	}

	imageFixtureExec(t, db, declarationsTableSQL)
	imageFixtureExec(t, db, "create table public.declared_fixture (n int); insert into public.declared_fixture values (1), (1)")
	wantOwed("no row", "")
	imageFixtureExec(t, db, "insert into index_build_declarations values (1, 'public', 'declared_fixture', 'declared_fixture_n', true, now())")
	wantOwed("no index", "public.declared_fixture_n on declared_fixture is missing")

	const build = "create unique index concurrently declared_fixture_n on public.declared_fixture (n)"
	if _, err := db.Pool.Exec(t.Context(), build); err == nil {
		t.Fatal("the unique build passed over a duplicate, so it left no invalid index")
	}
	wantOwed("a failed build's index", "public.declared_fixture_n on declared_fixture is invalid, or its build still runs")
	imageFixtureExec(t, db, "drop index public.declared_fixture_n")
	imageFixtureExec(t, db, "create index declared_fixture_n on public.declared_fixture (n)")
	wantOwed("an index of the name that is not unique", "public.declared_fixture_n on declared_fixture is not unique")
	imageFixtureExec(t, db, "drop index public.declared_fixture_n")
	imageFixtureExec(t, db, "truncate public.declared_fixture")
	imageFixtureExec(t, db, build)
	wantOwed("the index is built and its row stands", "")

	job, err := db.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer job.Release()
	const jobKey int64 = 0x4F57454449445842
	if _, err := job.Exec(t.Context(), "select pg_advisory_lock($1)", jobKey); err != nil {
		t.Fatal(err)
	}
	wantOwed("the job builds an index that no row declares", "a session holds the owed index build's advisory lock")
	if _, err := job.Exec(t.Context(), "select pg_advisory_unlock($1)", jobKey); err != nil {
		t.Fatal(err)
	}
	wantOwed("the job is done", "")
}

func TestImageGraphCommandReadsTargetSchemaAndRequiresFreshEpoch(t *testing.T) {
	for _, commit := range fillCompatibilityServers(t) {
		t.Run(commit, func(t *testing.T) {
			db := openFillCompatibilityDatabase(t, commit)
			partition, perKind := settleImageFixture(t, db)
			imageFixtureExec(t, db, fmt.Sprintf(`insert into public.meaning_vectors (project_key, kind, id, owner_id, model, embedding)
select p.key, k, k || '-graph-control', 'FILL-1', 'fixture', array_fill(1::real, array[1536])::halfvec(1536)
from projects p cross join unnest(array['issue','ask_part','message_block','document_block','comment_block']) k
where meaning_vectors_partition_name(p.key) = '%s'`, partition))
			dir := t.TempDir()
			pgFile, copyFile, kindsFile, outFile := filepath.Join(dir, "pg"), filepath.Join(dir, "copy.json"), filepath.Join(dir, "kinds.json"), filepath.Join(dir, "graphs.json")
			for path, body := range map[string]string{
				pgFile: db.Pool.Config().ConnString(), copyFile: `{"image_migrated":true}`,
				kindsFile: `{"bounds":{
					"issue":{"key":"issue","column":"embedding_prefix","predicate":"kind = 'issue'","bound":1,"large_when":">="},
					"ask_part":{"key":"ask","column":"embedding_prefix","predicate":"kind = 'ask_part'","bound":1,"large_when":">="},
					"message_block":{"key":"message","column":"embedding_prefix","predicate":"kind = 'message_block'","bound":1,"large_when":">="},
					"document_block":{"key":"document","column":"document_bits","predicate":"","bound":0,"large_when":">"},
					"comment_block":{"key":"comment","column":"comment_bits","predicate":"","bound":0,"large_when":">"}}}`,
			} {
				if err := os.WriteFile(path, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			run := func() (graphWalkableOut, int) {
				t.Helper()
				var stdout, stderr bytes.Buffer
				code, _ := runLoadgen([]string{"graph-walkable", "-pg-file", pgFile, "-copy-meta", copyFile, "-graph-kinds", kindsFile,
					"-bound", "issue>=1,ask_part>=1,message_block>=1,document_block>0,comment_block>0",
					"-out", outFile, "-wait", "-timeout", "50ms", "-interval", "10ms"}, &stdout, &stderr)
				t.Logf("graph-walkable exit %d: %s", code, &stderr)
				raw, readErr := os.ReadFile(outFile)
				if readErr != nil {
					t.Fatal(readErr)
				}
				var out graphWalkableOut
				if err := json.Unmarshal(raw, &out); err != nil {
					t.Fatal(err)
				}
				return out, code
			}
			if !perKind {
				out, code := run()
				if code != 5 || out.GaveUp != graphWaitUnmeasured || out.Readings != 1 || out.WalkableAt != nil {
					t.Fatalf("no residency: %+v, exit %d", out, code)
				}
				return
			}
			imageFixtureExec(t, db, `update meaning_vectors_residency_epochs set server_started = pg_postmaster_start_time() - interval '1 day'`)
			out, code := run()
			if code != 1 || out.WalkableAt != nil || out.AllLargeWalkable {
				t.Fatalf("previous epoch accepted: %+v, exit %d", out, code)
			}
			refreshImageFixtureResidency(t, db)
			out, code = run()
			if code != 0 || out.WalkableAt == nil || !out.AllLargeWalkable || !out.AllValidResident {
				t.Fatalf("fresh epoch refused: %+v, exit %d", out, code)
			}
			found := 0
			for _, graph := range out.Graphs {
				if graph.Partition == "public."+partition && graph.Present {
					found++
				}
			}
			if found != 5 {
				t.Fatalf("target partition has %d recorded graphs, want 5: %+v", found, out.Graphs)
			}
			var stdout, stderr bytes.Buffer
			code, _ = runLoadgen([]string{"graph-walkable", "-unknown"}, &stdout, &stderr)
			if code != 2 {
				t.Fatalf("unknown input exit %d: %s", code, &stderr)
			}
		})
	}
}
