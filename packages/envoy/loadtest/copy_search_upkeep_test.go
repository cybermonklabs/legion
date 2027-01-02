package main

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

func searchUpkeepExec(t *testing.T, database *store.Store, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func searchUpkeepRead(t *testing.T, database *store.Store, query string) string {
	t.Helper()
	var got string
	if err := database.Pool.QueryRow(t.Context(), query).Scan(&got); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return got
}

// openSearchUpkeepSource writes a public project and a private one, whose document has two versions.
// Five texts wait for a vector: an issue of each project and a window of each of the three comments.
// The private comment's window holds the vector of an older text, and the scrub makes one for its new
// text, so four texts wait after a scrub.
func openSearchUpkeepSource(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	writeSmallCopySource(t, database, "OPEN", 2)
	if !t.Run("write SHUT", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/projects", `{"key":"SHUT","name":"Private source"}`)
		copyTestPost(t, handler, "/api/v1/issues", `{"project":"SHUT","title":"Brindlemoor harvest","spec":"# Spec\n\nThe brindlemoor stands.\n"}`)
		copyTestPost(t, handler, "/api/v1/issues/SHUT-1/comments", `{"body":"The brindlemoor waits."}`)
		spec := searchUpkeepRead(t, database, `select id::text from artifacts where issue_key = 'SHUT-1' and is_primary`)
		copyTestPost(t, handler, "/api/v1/artifacts/"+spec+"/edits", `{"ops":[{"op":"replace","find":"The brindlemoor stands.","with":"The brindlemoor fell."}]}`)
	}) {
		t.FailNow()
	}
	searchUpkeepExec(t, database,
		`update projects set visibility = 'private' where key = 'SHUT'`,
		`select embedding_windows_enqueue('comment_block', 'comment/' || id, jsonb_build_array(jsonb_build_object('suffix', 'b9', 'text', body, 'covers', array['b9']))) from comments`,
		`update embeddings set embedding = array_fill(0.5::real, array[1536])::vector, embedded_hash = content_hash, model = 'm', embedded_at = now()
			where not (kind = 'issue' and id in ('OPEN-2', 'SHUT-1') or kind = 'comment_block' and id like '%#b9' and project_key = 'OPEN')`,
		`update embeddings set embedded_hash = 'older' where kind = 'comment_block' and id like '%#b9' and project_key = 'SHUT'`,
		`delete from embedding_queue q using embeddings e where (e.kind, e.id) = (q.kind, q.id) and e.embedded_hash = e.content_hash`)
	if waiting := searchUpkeepRead(t, database, `select concat_ws(' ', count(*), count(embedding), (select count(*) from embedding_queue))
		from embeddings where embedded_hash is distinct from content_hash`); waiting != "5 1 3" {
		t.Fatalf("premise: the source's texts that wait, those with an older vector and the queue's rows are %q, want 5, 1 and 3", waiting)
	}
	return database
}

// countSearchUpkeep runs the server's search upkeep until its first count stands and no change waits.
func countSearchUpkeep(t *testing.T, database *store.Store) {
	t.Helper()
	leases := storetest.RawLeases(t, database.Pool)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		upkeep.Run(ctx, upkeep.Config{Leases: leases})
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the search upkeep to stop", done)
	}()
	testwait.Eventually(t, "the search upkeep's first count", func() bool {
		var counted bool
		if err := database.Pool.QueryRow(ctx, `select marking and activated_at is not null and not exists (select from search_upkeep_marks where source = any($1))
			from search_upkeep_state where id`, upkeep.OwnSources).Scan(&counted); err != nil {
			t.Fatal(err)
		}
		return counted
	})
}

const searchUpkeepStateHeld = `num_nonnulls(holder, activated_at, older_seen_at, ages_filled_at, ages_cursor)`

// leaveSearchUpkeepActive counts the source's upkeep and leaves a change of a private title to apply.
// A finished count leaves no cursor, and one stopped among the ages leaves no end. The state gets both,
// so each value that a copy does not set back shows.
func leaveSearchUpkeepActive(t *testing.T, database *store.Store) {
	t.Helper()
	countSearchUpkeep(t, database)
	searchUpkeepExec(t, database,
		`update issues set title = 'Brindlemoor harvest moon' where key = 'SHUT-1'`,
		`update search_upkeep_state set older_seen_at = now() - interval '1 hour',
			ages_cursor = (select array[kind, id] from embeddings where kind in `+refs.WindowKinds+` order by kind desc, id desc limit 1)`,
		`insert into search_upkeep_enqueues (written_at, kind, id, content_hash, outcome) values (now(), 'issue', 'SHUT-1', 'h', 'queued')`,
		`insert into server_process_search_upkeep (instance) values (gen_random_uuid())`)
	if held := searchUpkeepRead(t, database, `select concat_ws(' ', marking, `+searchUpkeepStateHeld+`, exists (select from search_upkeep_marks where title = 'Brindlemoor harvest moon'),
		(select count(*) from embedding_queue)) from search_upkeep_state`); held != "t 5 t 5" {
		t.Fatalf("premise: whether the source's upkeep marks, its state's other values, whether a private change waits, and the queue's rows are %q, want t, 5, t and 5", held)
	}
}

// leaveSearchUpkeepOff turns the active upkeep off as search_upkeep_off does when an older server registers.
// For 150 seconds after that no server starts the count (upkeep.ReadGate).
func leaveSearchUpkeepOff(t *testing.T, database *store.Store) {
	t.Helper()
	leaveSearchUpkeepActive(t, database)
	searchUpkeepExec(t, database, `update search_upkeep_state set marking = false, activated_at = null, older_seen_at = clock_timestamp() where id`)
}

// stopCopyAtSearchUpkeepReset runs the copy until it has set the upkeep's state back and stops it before
// that is committed, after the copy emptied the upkeep's tables for the last time.
func stopCopyAtSearchUpkeepReset(t *testing.T, database *store.Store, opts copyOptions) {
	t.Helper()
	searchUpkeepExec(t, database,
		`create function loadtest_stop_reset() returns trigger language plpgsql as $$ begin raise exception 'stop at the reset'; end $$`,
		`create trigger loadtest_stop_reset after update of marking on search_upkeep_state for each row execute function loadtest_stop_reset()`)
	if _, err := copyDatabase(t.Context(), newStoreTestCopyTarget(t, database), opts); err == nil || !strings.Contains(err.Error(), "stop at the reset") {
		t.Fatalf("the copy that the trigger stops answered %v", err)
	}
	if held := searchUpkeepRead(t, database, `select concat_ws(' ', (select string_agg(step, ' ' order by step) from public.loadtest_copy_progress
		where step in ('`+copyStepNumbers+`', '`+copyStepRebuild+`')), `+searchUpkeepStateHeld+`) from search_upkeep_state`); held != copyStepNumbers+" 5" {
		t.Fatalf("premise: the stopped copy's last steps and its state's values are %q, want %s and 5", held, copyStepNumbers)
	}
	searchUpkeepExec(t, database, `drop trigger loadtest_stop_reset on search_upkeep_state`, `drop function loadtest_stop_reset()`)
}

// TestAServerCountsTheSearchUpkeepOfACopy copies a dump that lacks the search upkeep's tables, which the
// copy's migrations then make, and dumps taken after the upkeep was active: one multiplied, one at
// multiple 1 whose upkeep an older server turned off, and one whose copy stops at the reset of the
// state and is resumed. In each copy the upkeep's tables are empty, but for its state, which owes a
// first count, and the rows that writers lock, of which the copy keeps each one of the dump's. A
// server's first count then agrees with the server's own recount of the copy's rows, gives each
// current window its age, and queues each text that waits in embeddings.
func TestAServerCountsTheSearchUpkeepOfACopy(t *testing.T) {
	t.Parallel()
	for _, dump := range []struct {
		name     string
		multiple int
		migrate  bool
		stop     bool
		prepare  func(*testing.T, *store.Store)
	}{
		{"of a server without the upkeep", copyTestMultiple, true, false, func(t *testing.T, database *store.Store) {
			searchUpkeepExec(t, database,
				`drop table embedding_queue, search_upkeep_counts, search_upkeep_enqueues, search_upkeep_issues, search_upkeep_mark_texts, search_upkeep_marks,
					search_upkeep_state, search_upkeep_window_ages, search_upkeep_window_slots, server_process_search_upkeep`,
				`do $$ begin execute (select 'drop function ' || string_agg(oid::regprocedure::text, ', ') || ' cascade' from pg_proc
					where pronamespace = 'public'::regnamespace and (starts_with(proname, 'search_upkeep_') or proname = 'embedding_windows_enqueue')); end $$`,
				// The later ones change what the first ones make, so each runs again.
				`delete from schema_migrations where version between 20261224030000 and 20261224030651
					or version in (20261230073259, 20261230073300, 20261230094000)`)
		}},
		{"of a server with the upkeep active", copyTestMultiple, false, false, leaveSearchUpkeepActive},
		{"at multiple 1 with the upkeep off", 1, false, false, leaveSearchUpkeepOff},
		{"stopped at the reset and resumed", 2, false, true, leaveSearchUpkeepActive},
	} {
		t.Run(dump.name, func(t *testing.T) {
			t.Parallel()
			database := openSearchUpkeepSource(t)
			ctx := t.Context()
			dump.prepare(t, database)
			var slots string
			if !dump.migrate {
				if slots = searchUpkeepRead(t, database, `select coalesce(string_agg(slot::text, ','), '') from search_upkeep_window_slots`); slots == "" {
					t.Fatal("premise: the dump holds no row that writers lock")
				}
			}
			opts := copyOptions{CopyID: "search-upkeep", Multiple: dump.multiple, SkipMigrate: !dump.migrate, RecoveryPoint: time.Now().UTC()}
			if dump.stop {
				stopCopyAtSearchUpkeepReset(t, database, opts)
			}
			if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
				t.Fatalf("copyDatabase: %v", err)
			}
			for _, table := range []string{"embedding_queue", "search_upkeep_counts", "search_upkeep_enqueues", "search_upkeep_issues", "search_upkeep_mark_texts",
				"search_upkeep_marks", "search_upkeep_window_ages", "server_process_search_upkeep"} {
				if rows := countTable(t, ctx, database.Pool, table); rows != 0 {
					t.Errorf("the copy holds %d rows of %s, want none", rows, table)
				}
			}
			for _, kept := range []struct{ what, query, want string }{
				{"the upkeep's state, as marking and the number of its other values", `select concat_ws(' ', marking, ` + searchUpkeepStateHeld + `) from search_upkeep_state`, "t 0"},
				{"the dump's rows that writers lock and the copy lacks", `select count(*)::text from unnest('{` + slots + `}'::int[]) held (slot)
					where not exists (select from search_upkeep_window_slots s where s.slot = held.slot)`, "0"},
				{"the upkeep's triggers that are off", `select count(*)::text from pg_trigger where starts_with(tgname, 'search_upkeep_') and tgenabled = 'D'`, "0"},
			} {
				if got := searchUpkeepRead(t, database, kept.query); got != kept.want {
					t.Errorf("%s: the copy holds %q, want %q", kept.what, got, kept.want)
				}
			}

			countSearchUpkeep(t, database)
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			differences := map[upkeep.Class]int64{}
			windows, err := upkeep.MeasureDrift(ctx, tx, differences)
			if err != nil {
				t.Fatalf("recount the copy's rows: %v", err)
			}
			maps.DeleteFunc(differences, func(_ upkeep.Class, items int64) bool { return items == 0 })
			if len(differences) > 0 || len(windows) > 0 {
				t.Errorf("a recount differs from the first count by %v, and in the ages of %v", differences, windows)
			}
			for _, counted := range []struct{ what, query, want string }{
				{"issues whose class a recount changes, and issues", `select concat_ws(' ',
					(select count(*) from (select * from search_upkeep_issue_classes(null) except select key, has_text, matched, model, dead, waited_since from search_upkeep_issues) c),
					(select count(*) from search_upkeep_issues))`, fmt.Sprintf("0 %d", 3*dump.multiple)},
				{"current windows without an age, and whether a window is current", `select concat_ws(' ', count(*) filter (where a.id is null), count(*) > 0)
					from embeddings e left join search_upkeep_window_ages a using (kind, id)
					where e.kind in ` + refs.WindowKinds + ` and e.embedded_hash = e.content_hash and e.text_snapshot ~ '[^[:space:]]'`, "0 t"},
				{"texts that wait in embeddings alone, in the queue alone and in both", `select concat_ws(' ', count(*) filter (where q.id is null),
					count(*) filter (where e.id is null), count(*) filter (where q.id = e.id))
					from (select kind, id from embeddings where embedded_hash is distinct from content_hash) e full join embedding_queue q using (kind, id)`, fmt.Sprintf("0 0 %d", 4*dump.multiple)},
				{"private texts in the queue", `select count(*)::text from embedding_queue q where q::text ~* 'brindlemoor|SHUT-'`, "0"},
			} {
				if got := searchUpkeepRead(t, database, counted.query); got != counted.want {
					t.Errorf("%s: the count on the copy leaves %q, want %q", counted.what, got, counted.want)
				}
			}
		})
	}
}

const textsThatWaitByKind = `select coalesce(string_agg(kind || ' ' || n, ', ' order by kind), '') from (
	select kind, count(*) * %d as n from %s group by kind) waiting`

// TestAServerEmbedsNoReplicaWhoseSourceIsCurrentAgain copies four issues whose texts name an issue or
// an issue's address, so each replica's text differs from its source's. Three hold the vector of
// their present text and the fourth owes one. Once the server counted the copy and compared each
// issue's hash with its text, only what the source owed waits, once for each multiple. The second copy
// stops as the replicas get their hashes, and is resumed.
func TestAServerEmbedsNoReplicaWhoseSourceIsCurrentAgain(t *testing.T) {
	t.Parallel()
	const multiple = 3
	for _, stop := range []bool{false, true} {
		t.Run(fmt.Sprintf("stopped and resumed %t", stop), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			writeSmallCopySource(t, database, "OPEN", 4)
			embedder := embed.NewDev()
			if _, err := database.Pool.Exec(t.Context(), `update embeddings set embedding = array_fill(0.5::real, array[1536])::vector, model = $1,
				embedded_hash = content_hash, embedded_at = now() where not (kind = 'issue' and id = 'OPEN-4')`, embedder.Identity()); err != nil {
				t.Fatal(err)
			}
			searchUpkeepExec(t, database,
				`update issues set title = case key when 'OPEN-1' then 'Follow OPEN-2' when 'OPEN-2' then 'Read https://dispatch.example.test/issues/OPEN-3'
					when 'OPEN-3' then 'See dispatch://OPEN-1' else 'Follow OPEN-1' end`,
				`update embeddings e set text_snapshot = own.text, content_hash = own.hash, embedded_hash = case when e.embedding is not null then own.hash end
					from (select key, text, encode(sha256(convert_to(text, 'UTF8')), 'hex') as hash
						from (select key, issue_embedding_text(title, issue_embedding_spec(key)) as text from issues) texts) own
					where e.kind = 'issue' and e.id = own.key`,
				`delete from embedding_queue q using embeddings e where (e.kind, e.id) = (q.kind, q.id) and e.embedded_hash = e.content_hash`)
			owed := searchUpkeepRead(t, database, fmt.Sprintf(textsThatWaitByKind, multiple, `(select kind from embeddings where embedded_hash is distinct from content_hash
				union all select kind from embedding_queue q where not exists (select from embeddings e where (e.kind, e.id) = (q.kind, q.id))) source`))
			if !strings.Contains(owed, fmt.Sprintf("issue %d", multiple)) {
				t.Fatalf("premise: the source owes %q for each multiple, want one issue among them", owed)
			}
			opts := copyOptions{CopyID: "issue-hashes", Multiple: multiple, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}
			if stop {
				searchUpkeepExec(t, database,
					`create function loadtest_stop_hashes() returns trigger language plpgsql as $$ begin raise exception 'stop at the hashes'; end $$`,
					`create trigger loadtest_stop_hashes before update of content_hash on embeddings for each row
						when (old.embedded_hash is distinct from new.embedded_hash and old.kind = 'issue') execute function loadtest_stop_hashes()`)
				if _, err := copyDatabase(t.Context(), newStoreTestCopyTarget(t, database), opts); err == nil || !strings.Contains(err.Error(), "stop at the hashes") {
					t.Fatalf("the copy that the trigger stops answered %v", err)
				}
				searchUpkeepExec(t, database, `drop trigger loadtest_stop_hashes on embeddings`, `drop function loadtest_stop_hashes()`)
			}
			if _, err := copyDatabase(t.Context(), newStoreTestCopyTarget(t, database), opts); err != nil {
				t.Fatalf("copyDatabase: %v", err)
			}
			countSearchUpkeep(t, database)
			if err := embedqueue.Cover(t.Context(), heldEmbeddingQueue(t, database, embedder)); err != nil {
				t.Fatal(err)
			}
			if waiting := searchUpkeepRead(t, database, fmt.Sprintf(textsThatWaitByKind, 1, "embedding_queue")); waiting != owed {
				t.Errorf("the server embeds %q on the copy, want what the source owed, %q", waiting, owed)
			}
			if own := searchUpkeepRead(t, database, `select concat_ws(' ', count(*), count(distinct e.text_snapshot)) from issues i join embeddings e on e.kind = 'issue' and e.id = i.key
				where e.embedded_hash = encode(sha256(convert_to(issue_embedding_text(i.title, issue_embedding_spec(i.key)), 'UTF8')), 'hex')
					and e.text_snapshot = issue_embedding_text(i.title, issue_embedding_spec(i.key))`); own != "9 9" {
				t.Errorf("issues that hold the vector and the text of their own words, and those texts: %q, want 9 and 9", own)
			}
		})
	}
}

// TestTheScrubLeavesNoPrivateTextInTheSearchUpkeep scrubs a private issue and its document with the
// upkeep's triggers on, which write the old text and key into the upkeep's tables as the scrub
// replaces them. None is left there, nor in the queue.
func TestTheScrubLeavesNoPrivateTextInTheSearchUpkeep(t *testing.T) {
	t.Parallel()
	database := openSearchUpkeepSource(t)
	const private = `'brindlemoor|SHUT-'`
	tables := []string{"embedding_queue", "search_upkeep_mark_texts", "search_upkeep_marks"}
	searchUpkeepExec(t, database,
		`create schema loadtest_seen`,
		`create table loadtest_seen.written (held text)`,
		`create function loadtest_seen.keep() returns trigger language plpgsql as $$ begin insert into loadtest_seen.written values (new::text); return null; end $$`,
		`create trigger loadtest_seen after insert on search_upkeep_mark_texts for each row execute function loadtest_seen.keep()`,
		`create trigger loadtest_seen after insert on search_upkeep_marks for each row execute function loadtest_seen.keep()`)
	if _, _, err := scrubPrivateData(t.Context(), database, nil, 7, nil); err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}
	if searchUpkeepRead(t, database, `select count(*)::text from loadtest_seen.written where held ~* `+private) == "0" {
		t.Fatal("the scrub wrote no private text into the upkeep's tables, so the test reads nothing")
	}
	for _, table := range tables {
		if rows := searchUpkeepRead(t, database, `select count(*)::text from `+table+` t where t::text ~* `+private); rows != "0" {
			t.Errorf("%s rows of %s hold a private text after the scrub, want none", rows, table)
		}
	}
}
