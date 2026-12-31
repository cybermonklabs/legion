//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type standbyTrial struct {
	t, outer             *testing.T
	w                    *vectorArmWorld
	server               *standbyServer
	primary, standby     *store.Store
	onPrimary, onStandby http.Handler
	sent                 *storetest.StatementRecorder
	table, notes         []string
	logs                 []string
	saves                int
}

func (r *standbyTrial) note(format string, args ...any) {
	r.notes = append(r.notes, fmt.Sprintf(format, args...))
}

func (r *standbyTrial) openStandby() {
	r.sent = &storetest.StatementRecorder{}
	r.standby = r.server.open(r.outer, r.sent)
	if r.onPrimary == nil {
		r.onPrimary = r.asRequests(r.primary)
	}
	r.onStandby = r.asRequests(r.standby)
}

func (r *standbyTrial) asRequests(database *store.Store) http.Handler {
	r.outer.Helper()
	const name = "GET /api/v1/search"
	deps := r.w.served.Deps
	deps.Store = storetest.Request(r.outer, database)
	var answer http.HandlerFunc
	for _, route := range api.ServerRoutesForTest(testserver.DirectServer(deps)) {
		if route.Method+" "+route.Pattern == name {
			answer = route.Handler
		}
	}
	mux := http.NewServeMux()
	for _, route := range api.ServerRoutesForTest(r.w.served) {
		if route.Method+" "+route.Pattern != name {
			continue
		}
		route.Handler = func(w http.ResponseWriter, request *http.Request) {
			viewer, err := r.w.served.CallerViewer(request)
			if err != nil {
				http.Error(w, err.Error(), http.StatusTeapot)
				return
			}
			answer(w, request.WithContext(store.WithViewer(request.Context(), store.Viewer{Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open})))
		}
		mux.HandleFunc(name, api.ServerRouteHandlerForTest(r.w.served, route))
	}
	return mux
}

func (r *standbyTrial) limitedSearches(handler http.Handler) map[string][]string {
	read := map[string][]string{}
	for _, reader := range []string{"alice", "rita@example.com"} {
		for _, filter := range []string{"", "&project=SIDE", "&kind=issue"} {
			response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?keywords_only=true&limit=50&q=aurora+tidewater"+filter, reader, ""))
			read[reader+filter] = []string{fmt.Sprint(response.Code), answerBody(response.Body.Bytes())}
		}
	}
	return read
}

func (r *standbyTrial) part(name string, run func()) {
	if !r.outer.Run(name, func(t *testing.T) {
		r.t = t
		defer func() { r.t = r.outer }()
		run()
	}) {
		r.note("THE PART %q FAILED", name)
	}
}

func (r *standbyTrial) await() {
	r.t.Helper()
	var last error
	for range 20 {
		r.exec(r.primary, "select pg_current_xact_id()")
		position, err := flushedPosition(r.t.Context(), r.primary.Pool)
		if err == nil {
			err = awaitReplay(testwait.Context(r.t), r.standby.Pool, position)
		}
		if err == nil {
			return
		}
		last = err
	}
	r.t.Fatalf("the standby did not catch up: %v", last)
}

func sqlState(err error) string {
	var refused *pgconn.PgError
	if errors.As(err, &refused) {
		return refused.Severity + " " + refused.Code + " " + refused.Message
	}
	return fmt.Sprint(err)
}

func (r *standbyTrial) read(database *store.Store, settings, sql string, args ...any) []string {
	ctx := r.t.Context()
	tx, err := database.Pool.BeginTx(ctx, core.PresentSearchTxForTest)
	if err != nil {
		return []string{"begin: " + sqlState(err)}
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if settings != "" {
		if _, err := tx.Exec(ctx, settings); err != nil {
			return []string{"settings: " + sqlState(err)}
		}
	}
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return []string{"query: " + sqlState(err)}
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return []string{"rows: " + sqlState(err)}
	}
	return read
}

type trialIndex struct{ Name, Table, Expression, Predicate, Class string }

func (r *standbyTrial) indexes(method string) []trialIndex {
	r.t.Helper()
	rows, err := r.primary.Pool.Query(r.t.Context(), `select c.relname, i.indrelid::regclass::text, pg_get_indexdef(c.oid, 1, true),
		coalesce(pg_get_expr(i.indpred, i.indrelid), 'true'), o.opcname
		from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am a on a.oid = c.relam join pg_opclass o on o.oid = i.indclass[0]
		where a.amname = $1 and i.indisvalid order by c.relname`, method)
	if err != nil {
		r.t.Fatalf("read the %s indexes: %v", method, err)
	}
	indexes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[trialIndex])
	if err != nil {
		r.t.Fatalf("read the %s indexes: %v", method, err)
	}
	return indexes
}

func (r *standbyTrial) rawKeywords(database *store.Store, cache string) map[string][]string {
	read := map[string][]string{}
	for _, index := range r.indexes("bm25") {
		if index.Table != "search_items" {
			continue
		}
		for _, words := range []string{"aurora tidewater", "tidewater"} {
			score := index.Expression + ` <@> to_bm25query($1, '` + index.Name + `')`
			read[index.Name+" "+words] = r.read(database, "set local enable_seqscan = off; set local enable_bitmapscan = off; set local pg_textsearch.memtable_cache_enabled = "+cache,
				`select kind || ' ' || id || ' ' || (`+score+`)::float8::text from search_items where `+index.Predicate+` order by `+score+` limit 100`, words)
		}
	}
	return read
}

func walkStatement(index trialIndex, rows int) string {
	operator := "<=>"
	if index.Class == "bit_hamming_ops" {
		operator = "<~>"
	}
	distance := index.Expression + " " + operator + " (select " + index.Expression + " from " + index.Table + " where " + index.Predicate + " and " + index.Expression + " is not null order by id limit 1)"
	return fmt.Sprintf("select id || ' ' || coalesce((%s)::text, 'none') from %s where %s order by %s limit %d", distance, index.Table, index.Predicate, distance, rows)
}

const walkSettings = "set local enable_seqscan = off; set local enable_sort = off; set local enable_bitmapscan = off; set local hnsw.ef_search = 200"

func (r *standbyTrial) rawWalks(database *store.Store) map[string][]string {
	read := map[string][]string{}
	for _, index := range r.indexes("hnsw") {
		read[index.Name] = r.read(database, walkSettings, walkStatement(index, 100))
	}
	return read
}

func (r *standbyTrial) state(database *store.Store) map[string][]string {
	read := map[string][]string{"notes": r.read(database, "", `select count(*)::text from search_items_unwritten`)}
	for _, index := range r.indexes("bm25") {
		read[index.Name] = r.read(database, "", `select bm25_level_counts($1::text::regclass)::text`, index.Name)
	}
	return read
}

func answerBody(raw []byte) string {
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return string(raw)
	}
	for _, name := range []string{"took_ms", "search_id"} {
		delete(body, name)
	}
	plain, err := json.Marshal(body)
	if err != nil {
		return err.Error()
	}
	return string(plain)
}

func (r *standbyTrial) on(database *store.Store, target, reader string) (int, string) {
	api.ServerDetachedForTest(r.w.served).Wait()
	r.w.served.Deps.Store = database
	defer func() {
		api.ServerDetachedForTest(r.w.served).Wait()
		r.w.served.Deps.Store = r.primary
	}()
	response := apitest.ServeSearch(r.w.handler, apitest.SearchAs(target, reader, ""))
	return response.Code, answerBody(response.Body.Bytes())
}

func (r *standbyTrial) searches(database *store.Store) map[string][]string {
	read := map[string][]string{}
	for _, lists := range []bool{false, true} {
		r.w.served.Deps.SearchOneKeywordList, r.w.served.Deps.SearchOneListRestricted = lists, lists
		for _, reader := range []string{"alice", "rita@example.com"} {
			for _, words := range []string{"aurora tidewater", `"aurora tidewater"`} {
				for _, filter := range []string{"", "&project=SIDE", "&kind=comment"} {
					code, body := r.on(database, "/api/v1/search?keywords_only=true&limit=50&q="+url.QueryEscape(words)+filter, reader)
					read[fmt.Sprintf("one=%t %s %s%s", lists, reader, words, filter)] = []string{fmt.Sprint(code), body}
				}
			}
		}
	}
	r.w.served.Deps.SearchOneKeywordList, r.w.served.Deps.SearchOneListRestricted = false, false
	return read
}

func (r *standbyTrial) row(phase, what string, primary, standby map[string][]string) {
	var differ []string
	rows := 0
	for _, name := range slices.Sorted(maps.Keys(primary)) {
		rows += len(primary[name])
		if !slices.Equal(primary[name], standby[name]) {
			differ = append(differ, name)
		}
	}
	verdict := "SAME"
	if len(differ) > 0 {
		verdict = fmt.Sprintf("NOT THE SAME in %d: %v", len(differ), differ)
		first := differ[0]
		at := 0
		for at < min(len(primary[first]), len(standby[first])) && primary[first][at] == standby[first][at] {
			at++
		}
		r.note("%s | %s | %s differs from %d on: primary %.900v standby %.900v", phase, what, first, at,
			primary[first][min(at, len(primary[first])):], standby[first][min(at, len(standby[first])):])
	}
	r.table = append(r.table, fmt.Sprintf("| %s | %s | %d readings, %d rows | %d readings | %s |", phase, what, len(primary), rows, len(standby), verdict))
}

func (r *standbyTrial) compare(phase string) {
	r.t.Helper()
	r.await()
	r.row(phase, "each bm25 index of search_items: rows, order, scores", r.rawKeywords(r.primary, "off"), r.rawKeywords(r.standby, "off"))
	r.row(phase, "the same with the extension's cache on", r.rawKeywords(r.primary, "on"), r.rawKeywords(r.standby, "on"))
	primary := r.searches(r.primary)
	r.row(phase, "Dispatch keyword searches, both list settings", primary, r.searches(r.standby))
	limited := r.limitedSearches(r.onPrimary)
	r.row(phase, "Dispatch keyword searches as role dispatch_app under row security", limited, r.limitedSearches(r.onStandby))
	codes := map[string]int{}
	for _, answer := range limited {
		codes[answer[0]]++
	}
	r.note("%s: the primary's answers under row security by status %v", phase, codes)
	r.row(phase, "each vector graph: rows, order, distances", r.rawWalks(r.primary), r.rawWalks(r.standby))
	state := r.state(r.primary)
	r.row(phase, "segments by level and unwritten notes", state, r.state(r.standby))
	r.note("%s: unwritten notes %v, levels of %s %v", phase, state["notes"], core.SearchBM25IndexForTest, state[core.SearchBM25IndexForTest])
}

func (r *standbyTrial) save(rows int) {
	r.t.Helper()
	r.saves++
	draw := rand.New(rand.NewPCG(7302, uint64(r.saves)))
	texts := make([]string, rows)
	for at := range texts {
		texts[at] = keywordText(1+draw.IntN(5), draw.IntN(5), 3+draw.IntN(60), draw)
	}
	apitest.SeedExec(r.t, r.primary, "comments saved later", `insert into comments (issue_key, author, body, created_at)
		select p || '-1', '{"kind":"user","id":"alice"}', text, now() from unnest($1::text[]) text, unnest(array['HOME', 'SIDE']) p`, texts)
	apitest.DrainSearchItems(r.t, r.t.Context(), r.primary)
}

func (r *standbyTrial) join() {
	r.t.Helper()
	names, err := r.primary.SearchIndexNames(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	for _, name := range names {
		for ran := true; ran; {
			step, err := r.primary.CompactSearchIndex(r.t.Context(), name)
			if err != nil {
				r.t.Fatalf("join %s: %v", name, err)
			}
			if ran = step.Ran; ran {
				r.note("a join of %s: levels %v to %v", name, step.LevelsBefore, step.Levels)
			}
		}
	}
}

func (r *standbyTrial) exec(database *store.Store, sql string) {
	r.t.Helper()
	if _, err := database.Pool.Exec(r.t.Context(), sql); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
}

func (r *standbyTrial) connect() *pgx.Conn {
	r.t.Helper()
	config := r.server.at(r.primary.Pool.Config().ConnConfig)
	config.Tracer = nil
	conn, err := pgx.ConnectConfig(r.t.Context(), config)
	if err != nil {
		r.t.Fatalf("connect to the standby: %v", err)
	}
	r.t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func (r *standbyTrial) delay(value string) {
	r.t.Helper()
	r.exec(r.standby, "alter system set max_standby_streaming_delay = '"+value+"'")
	r.exec(r.standby, "select pg_reload_conf()")
	testwait.Until(r.t, "the standby's delay", func() (string, bool) {
		var now string
		err := r.standby.Pool.QueryRow(r.t.Context(), "select current_setting('max_standby_streaming_delay')").Scan(&now)
		return now, err == nil && now == value
	})
	r.exec(r.primary, "update standby_conflicts set n = n where id = 1")
	r.await()
}

func (r *standbyTrial) conflict(what string, savepoint, busy bool, cause func()) {
	ctx := r.t.Context()
	conn := r.connect()
	for _, sql := range []string{"begin isolation level repeatable read read only", "select count(*) from standby_conflicts", "savepoint held"} {
		if sql == "savepoint held" && !savepoint {
			continue
		}
		if _, err := conn.Exec(ctx, sql); err != nil {
			r.t.Fatalf("%s: %v", sql, err)
		}
	}
	var refused error
	if busy {
		done := make(chan error, 1)
		go func() {
			_, err := conn.Exec(ctx, "select pg_sleep(20)")
			done <- err
		}()
		testwait.Until(r.t, "the standby's reader to sleep", func() (int, bool) {
			var sleeping int
			err := r.standby.Pool.QueryRow(ctx, "select count(*) from pg_stat_activity where wait_event = 'PgSleep'").Scan(&sleeping)
			return sleeping, err == nil && sleeping > 0
		})
		cause()
		refused = <-done
	} else {
		cause()
		r.await()
		_, refused = conn.Exec(ctx, "select 1")
	}
	after := "connection ended"
	if !conn.IsClosed() {
		if _, err := conn.Exec(ctx, "rollback"); err != nil {
			after = "rollback failed: " + sqlState(err)
		} else if _, err := conn.Exec(ctx, "select 1"); err != nil {
			after = "no use after rollback: " + sqlState(err)
		} else {
			after = "connection lives after rollback"
		}
	}
	r.note("conflict by %s, savepoint open %t, statement running %t: %s; %s", what, savepoint, busy, sqlState(refused), after)
}

func (r *standbyTrial) conflicts() {
	r.t.Helper()
	ctx := r.t.Context()
	r.exec(r.primary, "create table standby_conflicts as select id, 0 as n from generate_series(1, 200) id")
	r.await()
	r.delay("0")
	vacuum := func() {
		r.exec(r.primary, "update standby_conflicts set n = n + 1")
		r.exec(r.primary, "vacuum standby_conflicts")
	}
	lock := func() {
		tx, err := r.primary.Pool.Begin(ctx)
		if err != nil {
			r.t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "lock table standby_conflicts in access exclusive mode"); err != nil {
			r.t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "update standby_conflicts set n = n + 1 where id = 1"); err != nil {
			r.t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			r.t.Fatal(err)
		}
	}
	for _, savepoint := range []bool{false, true} {
		for _, busy := range []bool{false, true} {
			r.conflict("a vacuum", savepoint, busy, vacuum)
			r.conflict("an exclusive lock", savepoint, busy, lock)
		}
	}
	beside := func(run func()) int {
		var stop atomic.Bool
		var churn sync.WaitGroup
		rounds := 0
		churn.Go(func() {
			for !stop.Load() {
				rounds++
				for _, sql := range []string{"update standby_conflicts set n = n + 1", "vacuum standby_conflicts"} {
					if _, err := r.primary.Pool.Exec(ctx, sql); err != nil {
						return
					}
				}
			}
		})
		run()
		stop.Store(true)
		churn.Wait()
		return rounds
	}
	searches := func() (map[string]int, map[string]string) {
		answers, first := map[string]int{}, map[string]string{}
		for at := range 80 {
			target := "/api/v1/search?limit=50&keywords_only=true&q=aurora+tidewater"
			if at%2 == 1 {
				target = "/api/v1/search?limit=50&q=keel+varnish"
			}
			code, body := r.on(r.standby, target, "alice")
			name := fmt.Sprintf("meaning %t: %d degraded %s", at%2 == 1, code, degradedOf(body))
			answers[name]++
			if code != http.StatusOK && first[name] == "" {
				first[name] = body
			}
		}
		return answers, first
	}
	for _, feedback := range []string{"off", "on"} {
		r.exec(r.standby, "alter system set hot_standby_feedback = "+feedback)
		r.exec(r.standby, "select pg_reload_conf()")
		testwait.Until(r.t, "the primary to hear of the standby's snapshots", func() (int, bool) {
			var held int
			err := r.primary.Pool.QueryRow(ctx, "select count(*) from pg_stat_replication where backend_xmin is not null").Scan(&held)
			return held, err == nil && (held > 0) == (feedback == "on")
		})
		var answers map[string]int
		var first map[string]string
		rounds := beside(func() { answers, first = searches() })
		r.note("80 searches on the standby with max_standby_streaming_delay = 0 and hot_standby_feedback %s, beside %d rounds of update and vacuum: %v; first refusals %.700v", feedback, rounds, answers, first)
	}
	r.exec(r.standby, "alter system set hot_standby_feedback = off")
	r.delay("30s")
}

func degradedOf(body string) string {
	var answer struct {
		Degraded string `json:"degraded"`
	}
	_ = json.Unmarshal([]byte(body), &answer)
	return fmt.Sprintf("%q", answer.Degraded)
}

func hitsOf(body string) string {
	var answer struct {
		Degraded string           `json:"degraded"`
		Results  []map[string]any `json:"results"`
	}
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		return body
	}
	kinds := map[string]int{}
	for _, result := range answer.Results {
		kinds[fmt.Sprint(result["kind"])]++
	}
	return fmt.Sprintf("degraded %q, hits by kind %v", answer.Degraded, kinds)
}

func plainRows(t *testing.T, rows []core.MeaningRowForTest) []string {
	t.Helper()
	plain := make([]string, len(rows))
	for at, row := range rows {
		written, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		plain[at] = string(written)
	}
	return plain
}

func (r *standbyTrial) meaningSearches(when string) {
	r.t.Helper()
	served := r.w.served
	for _, way := range []struct {
		name    string
		arms    bool
		helpers int
		one     bool
	}{{"the vector queue", true, 0, false}, {"the vector queue, one keyword list", true, 0, true}, {"the vector queue without helpers", true, -1, false}, {"no vector queue", false, 0, false}} {
		served.Deps.MeaningVectorArms, served.MeaningQueueHelpers, served.Deps.SearchOneKeywordList = way.arms, way.helpers, way.one
		for _, words := range []string{searchAtCutQuery, "keel varnish"} {
			target := "/api/v1/search/results?limit=50&q=" + url.QueryEscape(words)
			code, body := r.on(r.primary, target, "alice")
			mark := len(r.sent.Statements())
			onStandby, standbyBody := r.on(r.standby, target, "alice")
			sent := r.sent.Statements()[mark:]
			helped := 0
			for _, sql := range sent {
				if strings.Contains(sql, "set transaction snapshot") {
					helped++
				}
			}
			r.row(when, "search with meaning, "+way.name+", "+words, map[string][]string{"answer": {fmt.Sprint(code), body}}, map[string][]string{"answer": {fmt.Sprint(onStandby), standbyBody}})
			r.note("%s: search with meaning, %s, %q: primary %d %s; standby %d %s, %d helpers began there", when, way.name, words, code, hitsOf(body), onStandby, hitsOf(standbyBody), helped)
		}
	}
	served.Deps.MeaningVectorArms, served.MeaningQueueHelpers, served.Deps.SearchOneKeywordList = true, 0, false
}

func (r *standbyTrial) meaning() {
	r.t.Helper()
	r.meaningSearches("as it is")
	parameters := core.SearchParameters{Text: searchAtCutQuery, Project: "ARM", Limit: core.SearchDefaultLimit,
		Viewer: model.Viewer{Person: "alice", Sees: []string{"ARM"}}, Who: model.Actor{Kind: "user", ID: "alice"}}
	for _, arm := range core.MeaningVectorFormArmsForTest {
		item, settings := r.w.meaningItemOf(r.t, parameters, arm, core.MeaningWalkItemForTest, "ARM")
		_, primary := runMeaningItem(r.t, r.primary, item, settings)
		_, standby := runMeaningItem(r.t, r.standby, item, settings)
		r.row("meaning", "Dispatch's own walk statement", map[string][]string{"walk": plainRows(r.t, primary)}, map[string][]string{"walk": plainRows(r.t, standby)})
		r.note("Dispatch's own walk statement answers on the standby %d rows: %.200v", len(standby), plainRows(r.t, standby))
	}
	conn, other := r.connect(), r.connect()
	ctx := r.t.Context()
	var snapshot string
	if _, err := conn.Exec(ctx, "begin isolation level repeatable read read only"); err != nil {
		r.t.Fatal(err)
	}
	err := conn.QueryRow(ctx, "select pg_export_snapshot()").Scan(&snapshot)
	r.note("pg_export_snapshot on the standby: %q, %s", snapshot, sqlState(err))
	if err == nil {
		_, err = other.Exec(ctx, "begin isolation level repeatable read read only")
		if err == nil {
			_, err = other.Exec(ctx, "set transaction snapshot '"+snapshot+"'")
		}
		r.note("set transaction snapshot on the standby: %s", sqlState(err))
	}
	core.NewMeaningVectorResidency().Prewarm(context.Background(), r.standby, time.Minute)
	r.note("tables that a standby cannot read (unlogged, temporary): %v", r.read(r.primary, "", `select relname || ' ' || relkind::text || ' ' || relpersistence::text from pg_class where relpersistence in ('u', 't') order by 1`))
	r.note("the standby's reading of meaning_vectors_residency: %v", r.read(r.standby, "", `select count(*)::text from meaning_vectors_residency`))
	r.note("the standby's reading of meaning_vectors_residency_epochs: %v", r.read(r.standby, "", `select count(*)::text from meaning_vectors_residency_epochs`))
	r.exec(r.primary, "alter table meaning_vectors_residency_epochs set logged")
	r.exec(r.primary, "alter table meaning_vectors_residency set logged")
	r.await()
	r.meaningSearches("both residency tables logged, every slice walked")
	r.w.served.ForceMeaningVectorWalk = false
	r.meaningSearches("both residency tables logged, small slices read exactly")
	r.w.served.ForceMeaningVectorWalk = true
}

func (r *standbyTrial) restart() {
	r.t.Helper()
	r.logs = append(r.logs, r.server.server.Output.String())
	r.server.stop(r.outer)
	r.server.start(r.outer)
	r.openStandby()
}

func (r *standbyTrial) warmth() {
	r.t.Helper()
	ctx := r.t.Context()
	r.exec(r.primary, "create extension if not exists pg_prewarm")
	r.exec(r.primary, "checkpoint")
	r.await()
	r.exec(r.standby, "checkpoint")
	r.restart()
	conn := r.connect()
	graphs, texts := r.indexes("hnsw"), r.indexes("bm25")
	var names []string
	read := func(moment string) {
		if _, err := conn.Exec(ctx, "select pg_stat_force_next_flush()"); err != nil {
			r.t.Fatal(err)
		}
		var ofIndexes, ofIO string
		err := conn.QueryRow(ctx, `select string_agg(indexrelname || ' read ' || idx_blks_read || ' hit ' || idx_blks_hit, ', ' order by indexrelname)
			from pg_statio_all_indexes where indexrelname = any($1) and idx_blks_read + idx_blks_hit > 0`, names).Scan(&ofIndexes)
		if err != nil {
			ofIndexes = sqlState(err)
		}
		err = conn.QueryRow(ctx, `select string_agg(context || ' reads ' || coalesce(reads, 0) || ' hits ' || coalesce(hits, 0), ', ' order by context)
			from pg_stat_io where backend_type = 'client backend' and object = 'relation' and coalesce(reads, 0) + coalesce(hits, 0) > 0`).Scan(&ofIO)
		if err != nil {
			ofIO = sqlState(err)
		}
		r.note("%s: pg_statio_all_indexes: %s; pg_stat_io: %s", moment, ofIndexes, ofIO)
	}
	largest := func(indexes []trialIndex) string {
		var name string
		if err := r.primary.Pool.QueryRow(ctx, `select relname from pg_class where relname = any($1) order by pg_relation_size(oid) desc, relname limit 1`, namesOf(indexes)).Scan(&name); err != nil {
			r.t.Fatal(err)
		}
		return name
	}
	graph := graphs[slices.IndexFunc(graphs, func(index trialIndex) bool { return index.Name == largest(graphs) })]
	words := largest(texts)
	names = []string{graph.Name, words}
	use := func() {
		for _, sql := range []string{"begin; " + walkSettings, walkStatement(graph, 100), "commit"} {
			if _, err := conn.Exec(ctx, sql); err != nil {
				r.note("the walk on the standby: %s", sqlState(err))
			}
		}
		if _, err := conn.Exec(ctx, "select id from search_items order by text <@> to_bm25query('aurora tidewater', '"+words+"') limit 50"); err != nil {
			r.note("the keyword read on the standby: %s", sqlState(err))
		}
	}
	read("after the standby's restart")
	use()
	read("after one walk of " + graph.Name + " that nothing warmed")
	for _, name := range []string{graph.Name, words} {
		var blocks int64
		err := conn.QueryRow(ctx, "select pg_prewarm($1::text::regclass)", name).Scan(&blocks)
		r.note("pg_prewarm(%s) on the standby: %d blocks, %s", name, blocks, sqlState(err))
	}
	read("after pg_prewarm")
	use()
	read("after one more walk")
	_, err := conn.Exec(ctx, "create temporary table standby_temporary (n int)")
	r.note("a temporary table on the standby: %s", sqlState(err))
	_, err = conn.Exec(ctx, "select pg_advisory_xact_lock(1)")
	r.note("an advisory lock on the standby: %s", sqlState(err))
	_, err = conn.Exec(ctx, "select nextval('search_items_moved')")
	r.note("nextval on the standby: %s", sqlState(err))
	_, err = conn.Exec(ctx, "select kind from search_items limit 1 for share")
	r.note("select for share on the standby: %s", sqlState(err))
	_, err = conn.Exec(ctx, "select bm25_spill_index($1::text)", words)
	r.note("bm25_spill_index on the standby: %s", sqlState(err))
}

func namesOf(indexes []trialIndex) []string {
	names := make([]string, len(indexes))
	for at, index := range indexes {
		names[at] = index.Name
	}
	return names
}

func (r *standbyTrial) churn() {
	r.t.Helper()
	ctx := r.t.Context()
	var stop atomic.Bool
	var readers sync.WaitGroup
	var mu sync.Mutex
	walks, failed := 0, map[string]int{}
	graphs := r.indexes("hnsw")
	for range 4 {
		readers.Go(func() {
			for !stop.Load() {
				for _, index := range graphs {
					answer := r.read(r.standby, walkSettings, walkStatement(index, 100))
					mu.Lock()
					walks++
					if len(answer) == 1 && strings.Contains(answer[0], ": ") {
						failed[answer[0]]++
					}
					mu.Unlock()
				}
			}
		})
	}
	searches := map[string]int{}
	readers.Go(func() {
		for !stop.Load() {
			code, body := r.on(r.standby, "/api/v1/search?keywords_only=true&limit=50&q=aurora+tidewater", "alice")
			mu.Lock()
			searches[fmt.Sprintf("%d degraded %s", code, degradedOf(body))]++
			mu.Unlock()
		}
	})
	for round := range 12 {
		r.save(20)
		spillSearchIndexes(r.t, r.primary)
		if round%4 == 3 {
			r.join()
			r.exec(r.primary, "vacuum search_items")
		}
		if _, err := r.primary.Pool.Exec(ctx, `delete from meaning_vectors where project_key = 'ARM' and id like '%#x%' and (hashtext(id) & 15) = $1`, round); err != nil {
			r.t.Fatalf("delete vectors: %v", err)
		}
		r.exec(r.primary, "vacuum meaning_vectors")
		r.seedVectors(200, 10_000*(round+1))
	}
	r.await()
	stop.Store(true)
	readers.Wait()
	r.note("beside 12 rounds of saves, write-outs, 3 rounds of joins and vacuums on the primary: searches on the standby %v; %d walks on the standby, failed %v", searches, walks, failed)
}

func (r *standbyTrial) seedVectors(rows, from int) {
	r.t.Helper()
	apitest.SeedExec(r.t, r.primary, "a crowd of vectors", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select m.project_key, m.kind, m.owner_id || '#x' || g, m.owner_id, m.author_kind, m.model,
		       (select array_agg(random() - 0.5 + 0 * g * d) from generate_series(1, 1536) d)::halfvec(1536)
		  from (select distinct on (kind) * from meaning_vectors where project_key = 'ARM' and kind in ('comment_block', 'document_block') and id not like '%#x%' order by kind, id) m,
		       generate_series($2::int, $2::int + $1::int - 1) g`, rows, from)
}

func (r *standbyTrial) refusals() []string {
	r.logs = append(r.logs, r.server.server.Output.String())
	counts := map[string]int{}
	for _, output := range r.logs {
		var refused string
		for line := range strings.SplitSeq(strings.ReplaceAll(output, "\n\t", " "), "\n") {
			for _, level := range []string{"ERROR:  ", "FATAL:  "} {
				if _, text, found := strings.Cut(line, level); found {
					refused = level + text
				}
			}
			if _, text, found := strings.Cut(line, "STATEMENT:  "); found && refused != "" {
				counts[fmt.Sprintf("%s <- %.260s", refused, strings.Join(strings.Fields(text), " "))]++
				refused = ""
			}
		}
	}
	var lines []string
	for _, line := range slices.Sorted(maps.Keys(counts)) {
		lines = append(lines, fmt.Sprintf("%d times: %s", counts[line], line))
	}
	return lines
}

func TestTrialOfASearchOnAHotStandby(t *testing.T) {
	primary := flushedStore(t)
	options := testserver.TestServerOptions{Store: primary, ForceMeaningVectorWalk: true}
	options.SearchItemsWorkerRuns = true
	w := newVectorArmWorldWith(t, "ARM", options)
	w.embedder.Vectors["keel varnish"] = apitest.QueryVector()
	r := &standbyTrial{t: t, outer: t, w: w, primary: primary}
	defer func() {
		t.Errorf("THE TABLE\n%s\nTHE NOTES\n%s", strings.Join(r.table, "\n"), strings.Join(r.notes, "\n"))
	}()
	r.note("versions: %v %v", r.read(primary, "", "select version()"), r.read(primary, "", "select extname || ' ' || extversion from pg_extension order by 1"))
	for _, project := range []string{"HOME", "SIDE"} {
		apitest.CreateInteractionIssue(t, w.handler, project, "Host thread", "")
	}
	testserver.SeedMember(t, primary, w.served.Deps, "rita@example.com", "restricted", "HOME")
	seedKeywordRows(t, primary, randomKeywordRows(rand.New(rand.NewPCG(7302, 0)), map[string]int{"HOME": 150, "SIDE": 150}))
	r.seedVectors(1000, 0)
	graphs(t, primary)
	w.prewarm(t, "ARM", "HOME", "SIDE")
	r.note("%d bm25 indexes %v; %d graphs %v", len(r.indexes("bm25")), namesOf(r.indexes("bm25")), len(r.indexes("hnsw")), namesOf(r.indexes("hnsw")))
	api.ServerDetachedForTest(w.served).Wait()

	began := time.Now()
	r.server = startStandby(t, primary)
	r.openStandby()
	r.note("the copy and the start of the standby took %s", time.Since(began).Round(time.Millisecond))
	r.note("the standby is in recovery: %v", r.read(r.standby, "", "select pg_is_in_recovery()::text"))
	r.part("copy", func() { r.compare("the copy") })
	r.part("meaning", r.meaning)
	r.part("saves", func() {
		r.save(60)
		r.compare("120 comments saved, none written out")
	})
	r.part("one save", func() {
		apitest.SearchComment(r.t, w.handler, "HOME-1", "alice", "Aurora aurora over the tidewater mark.")
		apitest.DrainSearchItems(r.t, r.t.Context(), primary)
		r.compare("one more comment by the API")
	})
	r.part("changes", func() {
		comment := apitest.SearchComment(r.t, w.handler, "HOME-1", "alice", "Aurora aurora over the tidewater mark once more.")
		apitest.SeedExec(r.t, primary, "comments changed", `update comments set body = body || ' tidewater aurora' where issue_key = 'SIDE-1' and body like 'aurora aurora%'`)
		apitest.DrainSearchItems(r.t, r.t.Context(), primary)
		if deleted := apitest.DispatchRequest(r.t, w.handler, http.MethodDelete, "/api/v1/comments/"+comment, map[string]any{}, "alice"); deleted.Code != http.StatusOK {
			r.t.Fatalf("delete the comment: %d %s", deleted.Code, deleted.Body)
		}
		apitest.DrainSearchItems(r.t, r.t.Context(), primary)
		r.compare("comments changed and one deleted")
	})
	r.part("write-out", func() {
		spillSearchIndexes(r.t, primary)
		r.compare("a write-out")
	})
	r.part("saves after the write-out", func() {
		r.save(40)
		r.compare("rows saved after the write-out")
	})
	r.part("joins", func() {
		for range 9 {
			r.save(4)
			spillSearchIndexes(r.t, primary)
		}
		r.join()
		r.compare("write-outs and joins of segments")
	})
	r.part("saves after the joins", func() {
		r.save(30)
		r.compare("rows saved after the joins")
	})
	r.part("vacuum", func() {
		r.exec(primary, "vacuum search_items")
		r.compare("a vacuum of search_items")
	})
	r.part("restart", func() {
		r.save(10)
		r.restart()
		r.compare("a restart of the standby, with rows in memory")
	})
	r.part("saves after the restart", func() {
		r.save(10)
		r.compare("rows saved after the restart")
	})
	r.part("checkpoint", func() {
		r.exec(primary, "checkpoint")
		r.save(10)
		r.compare("a checkpoint and more rows")
	})
	r.part("churn", r.churn)
	r.part("after the churn", func() { r.compare("the loop of saves, write-outs, joins and vacuums") })
	r.part("cut", func() {
		cut := w.Cut(r.t)
		w.Fill(r.t, cut)
		r.await()
		target := testserver.WithAsOf(r.t, "/api/v1/search/results?keywords_only=true&q=aurora+tidewater", cut)
		code, body := r.on(primary, target, "alice")
		onStandby, standbyBody := r.on(r.standby, target, "alice")
		r.row("a search at a cut", "Dispatch's search at a cut", map[string][]string{"cut": {fmt.Sprint(code), body}}, map[string][]string{"cut": {fmt.Sprint(onStandby), standbyBody}})
	})
	r.part("conflicts", r.conflicts)
	r.part("warmth", r.warmth)
	r.note("what the standby refused:\n%s", strings.Join(r.refusals(), "\n"))
}
