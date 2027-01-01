//go:build !race && testhooks

package documents_test

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	wordsSecond     = "words-second.md"
	wordsDocuments  = 167_567
	wordsQueueLimit = 65536
)

const fillOfWords = `insert into document_search (artifact_id, number, created_at, search)
select gen_random_uuid(), 1, '2026-01-01', array_to_tsvector(array(
	select case when pick < 0.50 then own.words[1 + floor(own.n * power(random(), 4))::integer]
		when pick < 0.75 then (select chr(97 + (i % 26)::integer) || substr(md5(i::text), 1, 8) from (select floor(200000 * power(random(), 2))::bigint as i where pick is not null) m)
		else (select chr(97 + (i % 26)::integer) || substr(md5(i::text), 1, 18) from (select (1000000 + floor(1e12 * random()))::bigint as i where pick is not null) u) end
	from (select random() as pick from generate_series(1, filled.words)) draw))
from (select least(14000, greatest(20, round(340 * exp(1.06 * sqrt(-2 * ln(1 - random())) * cos(2 * pi() * random())))))::integer as words from generate_series(1, $1::integer) n) filled,
	(select array_agg(word order by md5(word)) as words, count(*)::integer as n from (select unnest(tsvector_to_array(search)) as word from document_search where artifact_id = $2) w) own`

type wordsRig struct {
	*editRig
	recorder *partsTracer
	alone    *pgx.Conn
	given    map[string]editedDocument
	places   map[string][]string
	inserts  map[string]partsStatement
	edits    int
	cut      *asof.Cut
}

func (w *wordsRig) runs(t *testing.T, sql string, args ...any) time.Duration {
	t.Helper()
	began := time.Now()
	if _, err := w.alone.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", oneLine(sql, 200), err)
	}
	return time.Since(began)
}

func (w *wordsRig) count(t *testing.T, sql string, args ...any) (value int64) {
	t.Helper()
	if err := w.alone.QueryRow(context.Background(), sql, args...).Scan(&value); err != nil {
		t.Fatalf("%s: %v", oneLine(sql, 200), err)
	}
	return value
}

func connectAlone(t *testing.T, database *store.Store) *pgx.Conn {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	config := store.ConnForTest(tx).Config()
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	config.Tracer = nil
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, "set statement_timeout = 0"); err != nil {
		t.Fatal(err)
	}
	return conn
}

func fillWords(t *testing.T, database *store.Store, own string, documents, workers int) {
	t.Helper()
	ctx := context.Background()
	var wait sync.WaitGroup
	for range workers {
		conn := connectAlone(t, database)
		wait.Go(func() {
			for _, step := range []partsStatement{{sql: "set session_replication_role = replica"}, {sql: fillOfWords, args: []any{documents / workers, own}}} {
				if _, err := conn.Exec(ctx, step.sql, step.args...); err != nil {
					t.Errorf("fill the words: %v", err)
					return
				}
			}
		})
	}
	wait.Wait()
	if t.Failed() {
		t.FailNow()
	}
}

type backendCounts struct{ records, pages, bytes, reads int64 }

func (w *wordsRig) counts(t *testing.T) (c backendCounts) {
	t.Helper()
	w.runs(t, "select pg_stat_force_next_flush()")
	ctx := context.Background()
	if err := w.alone.QueryRow(ctx, "select wal_records::bigint, wal_fpi::bigint, wal_bytes::bigint from pg_stat_get_backend_wal(pg_backend_pid())").Scan(&c.records, &c.pages, &c.bytes); err != nil {
		t.Fatalf("read the log's counts: %v", err)
	}
	c.reads = w.count(t, "select coalesce(sum(reads), 0)::bigint from pg_stat_get_backend_io(pg_backend_pid()) where object = 'relation'")
	return c
}

func middle(values []int64) int64 {
	values = slices.Sorted(slices.Values(values))
	return values[len(values)/2]
}

func longest(times []time.Duration) float64 { return ms(slices.Max(times)) }

func (w *wordsRig) edited(t *testing.T, document string) timedEdit {
	t.Helper()
	w.recorder.take()
	w.edits++
	phrases := w.places[document]
	phrase := phrases[w.edits%len(phrases)]
	return w.edit(t, w.given[document], editRequest{ops: []model.EditOp{{Op: "replace", Find: phrase, With: fmt.Sprintf("%s word%d", phrase, w.edits)}}})
}

func (w *wordsRig) databaseTime() (under time.Duration) {
	for _, trip := range w.recorder.take() {
		if trip.own && trip.phase == underTheLock {
			under += trip.ended.Sub(trip.began)
		}
		for _, statement := range trip.statements {
			if trip.own && strings.Contains(statement.sql, "insert into artifact_versions (") {
				w.inserts["last"] = statement
			}
		}
	}
	return under
}

func (w *wordsRig) arm(t *testing.T, arm string) {
	t.Helper()
	const rounds = 8
	for _, document := range []string{"spec-920KB", "document-200KB"} {
		w.edited(t, document)
		w.databaseTime()
		for _, mode := range []string{"after-a-checkpoint", "again"} {
			var holds, requests, databases []time.Duration
			var logged []int64
			for range rounds {
				if mode == "after-a-checkpoint" {
					w.runs(t, "checkpoint")
				}
				before := w.count(t, "select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), '0/0'::pg_lsn)::bigint")
				timed := w.edited(t, document)
				logged = append(logged, w.count(t, "select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), '0/0'::pg_lsn)::bigint")-before)
				holds, requests, databases = append(holds, timed.hold), append(requests, timed.request), append(databases, w.databaseTime())
			}
			fmt.Printf("WORDS-EDIT arm=%q document=%s mode=%s edits=%d hold=%.1f request=%.1f database=%.1f log=%d longest-hold=%.1f longest-database=%.1f\n", arm, document, mode, len(holds),
				medianMS(holds), medianMS(requests), medianMS(databases), middle(logged), longest(holds), longest(databases))
			insert := w.inserts["last"]
			insert.args = slices.Clone(insert.args)
			if sql := strings.Join(strings.Fields(insert.sql), " "); !strings.Contains(sql, "artifact_versions (artifact_id, number,") || !strings.Contains(sql, "values ($1, $2,") {
				t.Fatalf("the insert does not take the number as its second argument: %s", sql)
			}
			newest := w.count(t, "select max(number) from artifact_versions where artifact_id = $1", w.given[document].id)
			insert.args[1] = int(newest) + 1
			var took []time.Duration
			var records, pages, bytes, reads []int64
			for round := range rounds + 1 {
				if mode == "after-a-checkpoint" {
					w.runs(t, "checkpoint")
				}
				start := w.counts(t)
				w.runs(t, "begin")
				w.runs(t, "set constraints all immediate")
				spent := w.runs(t, insert.sql, insert.args...)
				w.runs(t, "rollback")
				end := w.counts(t)
				if round == 0 {
					continue
				}
				took = append(took, spent)
				records, pages = append(records, end.records-start.records), append(pages, end.pages-start.pages)
				bytes, reads = append(bytes, end.bytes-start.bytes), append(reads, end.reads-start.reads)
			}
			fmt.Printf("WORDS-STORE arm=%q document=%s mode=%s runs=%d took=%.1f longest=%.1f log-records=%d log-pages=%d log-bytes=%d reads=%d\n", arm, document, mode, len(took),
				medianMS(took), longest(took), middle(records), middle(pages), middle(bytes), middle(reads))
		}
	}
}

func (w *wordsRig) searches(t *testing.T, what string) {
	t.Helper()
	ctx := context.Background()
	if w.cut == nil {
		cut := apitest.DatabaseCut(t, w.database)
		apitest.FillTextVersionsPast(t, w.database, cut)
		w.cut = &cut
	}
	for _, word := range []string{"dispatch", "decision", "lock", "nosuchwordhere"} {
		var took, served []time.Duration
		var found int64
		for range 6 {
			tx, err := w.alone.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, "set local enable_seqscan = off"); err != nil {
				t.Fatal(err)
			}
			began := time.Now()
			if err := tx.QueryRow(ctx, "select count(*) from document_search v where v.search @@ websearch_to_tsquery('english', $1)", word).Scan(&found); err != nil {
				t.Fatalf("search the words: %v", err)
			}
			took = append(took, time.Since(began))
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			began = time.Now()
			response := apitest.DispatchRequest(t, w.handler, "GET", "/api/v1/search?q="+word+"&as_of="+url.QueryEscape(w.cut.String()), nil, "alice")
			served = append(served, time.Since(began))
			if response.Code != 200 {
				fmt.Printf("WORDS-REFUSED what=search status=%d body=%q\n", response.Code, oneLine(response.Body.String(), 300))
				break
			}
		}
		if len(took) < 2 {
			continue
		}
		fmt.Printf("WORDS-SEARCH what=%q word=%s found=%d index=%.1f as-of-search=%.1f longest=%.1f\n", what, word, found, medianMS(took[1:]), medianMS(served[min(1, len(served)-1):]), longest(served))
	}
}

type cleaned struct {
	began, ended time.Time
	pages        int64
}

func cleanEvery(t *testing.T, conn *pgx.Conn, every time.Duration) (stop func() []cleaned) {
	t.Helper()
	done, ended := make(chan struct{}), make(chan []cleaned)
	go func() {
		var all []cleaned
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-done:
				ended <- all
				return
			case <-tick.C:
				one := cleaned{began: time.Now()}
				if err := conn.QueryRow(context.Background(), "select gin_clean_pending_list('document_search_vector')").Scan(&one.pages); err != nil {
					t.Errorf("empty the queue: %v", err)
				}
				one.ended = time.Now()
				all = append(all, one)
			}
		}
	}()
	return func() []cleaned { close(done); return <-ended }
}

func printCleaned(what string, all []cleaned) {
	var took []time.Duration
	var pages []int64
	for _, one := range all {
		if one.pages > 0 {
			took, pages = append(took, one.ended.Sub(one.began)), append(pages, one.pages)
		}
	}
	if len(took) == 0 {
		fmt.Printf("WORDS-QUEUE what=%q emptied=0\n", what)
		return
	}
	fmt.Printf("WORDS-QUEUE what=%q emptied=%d took=%.1f longest=%.1f pages=%d most-pages=%d\n", what, len(took), medianMS(took), longest(took), middle(pages), slices.Max(pages))
}

func (w *wordsRig) savesBesideTheCleaner(t *testing.T, cleaner *pgx.Conn, what string, saves int, every time.Duration) {
	t.Helper()
	type save struct {
		began, ended   time.Time
		hold, database time.Duration
	}
	var all []save
	stop := cleanEvery(t, cleaner, every)
	for range saves {
		began := time.Now()
		timed := w.edited(t, "spec-920KB")
		all = append(all, save{began: began, ended: time.Now(), hold: timed.hold, database: w.databaseTime()})
	}
	emptied := stop()
	printCleaned(what, emptied)
	var holds, databases [2][]time.Duration
	for _, one := range all {
		beside := 0
		if slices.ContainsFunc(emptied, func(c cleaned) bool { return c.pages > 0 && c.began.Before(one.ended) && c.ended.After(one.began) }) {
			beside = 1
		}
		holds[beside], databases[beside] = append(holds[beside], one.hold), append(databases[beside], one.database)
	}
	for beside, name := range []string{"alone", "while the queue is emptied"} {
		if len(holds[beside]) > 0 {
			fmt.Printf("WORDS-BESIDE what=%q saves=%q count=%d hold=%.1f longest-hold=%.1f database=%.1f longest-database=%.1f\n", what, name, len(holds[beside]),
				medianMS(holds[beside]), longest(holds[beside]), medianMS(databases[beside]), longest(databases[beside]))
		}
	}
}

//nolint:paralleltest // it times the work of the whole process.
func TestALargeIndexOfWords(t *testing.T) {
	file := os.Getenv(givenFileEnv)
	if file == "" {
		t.Skip("no given document")
	}
	text, err := os.ReadFile(file) //nolint:gosec // G304: the file that the caller names.
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	plain := withoutTypedBlocks(string(text))
	second := shortened(t, plain, 200_000)
	database := storetest.OpenFilled(t, storetest.Filled{Key: "two documents beside a large index", Fill: func(_ context.Context, database *store.Store) error {
		server := newEditServer(t, database, nil)
		server.namedIssues(t, plain)
		server.uploadWarmUp(t)
		server.uploadOnItsIssue(t, plain)
		server.upload(t, wordsSecond, second)
		server.index(t)
		server.stop()
		return nil
	}})
	tracer := &editTracer{}
	recorder := &partsTracer{editTracer: tracer}
	rig := newEditRigOn(newEditServer(t, database, recorder), newEditServer(t, database, nil), tracer)
	warmUp(t, rig, rig.named(t, warmUpDocument))
	w := &wordsRig{
		editRig: rig, recorder: recorder, alone: connectAlone(t, database), inserts: map[string]partsStatement{}, places: map[string][]string{},
		given: map[string]editedDocument{"spec-920KB": rig.given(t), "document-200KB": rig.named(t, wordsSecond)},
	}
	for name, document := range w.given {
		tree := treeOf(t, decodedState(t, rig.stored(t, document)))
		for _, place := range manyPlaces(markdownOf(t, tree), tree, 12, 1) {
			w.places[name] = append(w.places[name], place.phrase)
		}
		words := w.count(t, "select length(search) from document_search where artifact_id = $1", document.id)
		fmt.Printf("WORDS-DOCUMENT name=%s text=%d words=%d places=%d\n", name, len(markdownOf(t, tree)), words, len(w.places[name]))
	}
	w.arm(t, "a small index")

	began := time.Now()
	w.runs(t, "drop index document_search_vector")
	fillWords(t, database, w.given["spec-920KB"].id, wordsDocuments, 4)
	fmt.Printf("WORDS-FILL documents=%d seconds=%.0f\n", w.count(t, "select count(*) from document_search"), time.Since(began).Seconds())
	began = time.Now()
	w.runs(t, "set maintenance_work_mem = '2GB'")
	w.runs(t, "set max_parallel_maintenance_workers = 0")
	w.runs(t, "create index document_search_vector on document_search using gin (search) with (fastupdate = off)")
	w.runs(t, "vacuum (analyze)")
	fmt.Printf("WORDS-INDEX bytes=%d table=%d seconds=%.0f shared-buffers=%d\n", w.count(t, "select pg_relation_size('document_search_vector')"), w.count(t, "select pg_total_relation_size('document_search')"),
		time.Since(began).Seconds(), w.count(t, "select setting::bigint * 8192 from pg_settings where name = 'shared_buffers'"))

	w.arm(t, "today")
	w.searches(t, "today")

	w.runs(t, fmt.Sprintf("alter index document_search_vector set (fastupdate = on, gin_pending_list_limit = %d)", wordsQueueLimit))
	cleaner := connectAlone(t, database)
	stop := cleanEvery(t, cleaner, 3*time.Second)
	w.arm(t, "queue on, emptied every 3 s")
	printCleaned("the arm", stop())
	w.savesBesideTheCleaner(t, cleaner, "emptied every second", 40, time.Second)
	w.searches(t, "queue empty")
	for _, documents := range []int{400, 2600} {
		fillWords(t, database, w.given["spec-920KB"].id, documents, 1)
		w.searches(t, fmt.Sprintf("the words of %d more documents in the queue", documents))
	}
	w.savesBesideTheCleaner(t, cleaner, "a full queue emptied beside the saves", 20, 100*time.Millisecond)

	w.runs(t, "alter index document_search_vector set (fastupdate = off)")
	w.runs(t, "select gin_clean_pending_list('document_search_vector')")
	w.arm(t, "today, once more")
	var trigger string
	if err := w.alone.QueryRow(ctx, "select pg_get_functiondef('artifact_versions_search'::regproc)").Scan(&trigger); err != nil {
		t.Fatalf("read the trigger of the words: %v", err)
	}
	w.runs(t, "create or replace function artifact_versions_search() returns trigger language plpgsql as $$ begin new.search := ''::tsvector; return new; end $$")
	w.arm(t, "no words, the index stays")
	w.runs(t, "drop index document_search_vector")
	w.arm(t, "no words and no index")
	w.runs(t, trigger)
	w.arm(t, "words, no index")
}
