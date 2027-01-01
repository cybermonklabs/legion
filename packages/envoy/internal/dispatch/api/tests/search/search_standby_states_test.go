//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type standbyIndex struct{ Name, Table, Expression, Predicate, Class string }

type standbyReadings map[string][]string

type standbyStates struct {
	*vectorArmWorld
	server         *standbyServer
	standby        *store.Store
	limited        map[*store.Store]http.Handler
	byIndex, state []standbyReading
	draw           *rand.Rand
}

func readStandbyIndexes(t *testing.T, database *store.Store, method string) []standbyIndex {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select c.relname, i.indrelid::regclass::text, pg_get_indexdef(c.oid, 1, true),
		coalesce(pg_get_expr(i.indpred, i.indrelid), 'true'), o.opcname
		from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am a on a.oid = c.relam join pg_opclass o on o.oid = i.indclass[0]
		where a.amname = $1 and i.indisvalid order by c.relname`, method)
	if err != nil {
		t.Fatalf("read the %s indexes: %v", method, err)
	}
	indexes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[standbyIndex])
	if err != nil {
		t.Fatalf("read the %s indexes: %v", method, err)
	}
	if len(indexes) == 0 {
		t.Fatalf("the database has no %s index", method)
	}
	return indexes
}

func newStandbyStates(t *testing.T) *standbyStates {
	t.Helper()
	options := testserver.TestServerOptions{Store: flushedStore(t)}
	options.SearchItemsWorkerRuns = true
	s := &standbyStates{vectorArmWorld: newVectorArmWorldWith(t, "ARM", options), limited: map[*store.Store]http.Handler{}, draw: rand.New(rand.NewPCG(7302, 0))}
	for _, project := range []string{"HOME", "SIDE"} {
		apitest.CreateInteractionIssue(t, s.handler, project, "Host thread", "")
	}
	testserver.SeedMember(t, s.database, s.served.Deps, standbyReader, "restricted", "HOME")
	seedKeywordRows(t, s.database, randomKeywordRows(s.draw, map[string]int{"HOME": 40, "SIDE": 40}))
	apitest.SeedExec(t, s.database, "a crowd of vectors", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select m.project_key, m.kind, m.owner_id || '#x' || g, m.owner_id, m.author_kind, m.model,
		       (select array_agg(random() - 0.5 + 0 * g * d) from generate_series(1, 1536) d)::halfvec(1536)
		  from (select distinct on (kind) * from meaning_vectors where project_key = 'ARM' order by kind, id) m, generate_series(1, 150) g`)
	graphs(t, s.database)
	s.byIndex, s.state = readingsOf(readStandbyIndexes(t, s.database, "bm25"), readStandbyIndexes(t, s.database, "hnsw"))
	s.server = startStandby(t, s.database)
	s.openStandby(t)
	s.limited[s.database] = s.underRowSecurity(t, s.database)
	if _, err := s.standby.Pool.Exec(t.Context(), `select pg_wal_replay_pause()`); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *standbyStates) openStandby(t *testing.T) {
	t.Helper()
	delete(s.limited, s.standby)
	s.standby = s.server.open(t, nil)
	s.limited[s.standby] = s.underRowSecurity(t, s.standby)
}

func (s *standbyStates) underRowSecurity(t *testing.T, database *store.Store) http.Handler {
	t.Helper()
	const name = "GET /api/v1/search"
	deps := s.served.Deps
	deps.Store = storetest.Request(t, database)
	var answer http.HandlerFunc
	for _, route := range api.ServerRoutesForTest(testserver.DirectServer(deps)) {
		if route.Method+" "+route.Pattern == name {
			answer = route.Handler
		}
	}
	mux := http.NewServeMux()
	for _, route := range api.ServerRoutesForTest(s.served) {
		if route.Method+" "+route.Pattern != name {
			continue
		}
		route.Handler = func(w http.ResponseWriter, request *http.Request) {
			viewer, err := s.served.CallerViewer(request)
			if err != nil {
				http.Error(w, err.Error(), http.StatusTeapot)
				return
			}
			answer(w, request.WithContext(store.WithViewer(request.Context(), store.Viewer{Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open})))
		}
		mux.HandleFunc(name, api.ServerRouteHandlerForTest(s.served, route))
	}
	return mux
}

type standbyReading struct {
	name, settings, query string
	arguments             []any
}

func (r standbyReading) from(ctx context.Context, database *store.Store) (read []string, err error) {
	err = pgx.BeginTxFunc(ctx, database.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if r.settings != "" {
			if _, err := tx.Exec(ctx, r.settings); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, r.query, r.arguments...)
		if err != nil {
			return err
		}
		read, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	return read, err
}

func readingsOf(keywords, graphs []standbyIndex) (byIndex, state []standbyReading) {
	const onlyByIndex = "set local enable_seqscan = off; set local enable_bitmapscan = off; set local enable_sort = off; "
	state = []standbyReading{{name: "unwritten notes", query: `select count(*)::text from search_items_unwritten`}}
	for _, index := range keywords {
		state = append(state, standbyReading{name: "segments of " + index.Name, query: `select bm25_level_counts($1::text::regclass)::text`, arguments: []any{index.Name}})
		if index.Table == "search_items" {
			score := index.Expression + ` <@> to_bm25query($1, '` + index.Name + `')`
			byIndex = append(byIndex, standbyReading{name: "keywords by " + index.Name, settings: onlyByIndex + "set local pg_textsearch.memtable_cache_enabled = off",
				query:     `select kind || ' ' || id || ' ' || (` + score + `)::float8::text from search_items where ` + index.Predicate + ` order by ` + score + ` limit 100`,
				arguments: []any{"aurora tidewater"}})
		}
	}
	for _, index := range graphs {
		operator := map[bool]string{true: "<~>", false: "<=>"}[index.Class == "bit_hamming_ops"]
		distance := index.Expression + " " + operator + " (select " + index.Expression + " from " + index.Table + " where " + index.Predicate + " and " + index.Expression + " is not null order by id limit 1)"
		byIndex = append(byIndex, standbyReading{name: "walk of " + index.Name, settings: onlyByIndex + "set local hnsw.ef_search = 100",
			query: "select id || ' ' || coalesce((" + distance + ")::text, 'none') from " + index.Table + " where " + index.Predicate + " order by " + distance + " limit 50"})
	}
	return byIndex, state
}

func standbySearchAnswer(t *testing.T, handler http.Handler, target, reader string) []string {
	t.Helper()
	response := apitest.ServeSearch(handler, apitest.SearchAs(target, reader, ""))
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: %d %s", target, reader, response.Code, response.Body)
	}
	body := apitest.DecodeBody[map[string]any](t, response)
	delete(body, "took_ms")
	delete(body, "search_id")
	plain, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return []string{string(plain)}
}

func (s *standbyStates) read(t *testing.T, database *store.Store) standbyReadings {
	t.Helper()
	read := standbyReadings{}
	for _, reading := range slices.Concat(s.state, s.byIndex) {
		rows, err := reading.from(t.Context(), database)
		if err != nil {
			t.Fatalf("read the %s: %v", reading.name, err)
		}
		read[reading.name] = rows
	}
	const target = "/api/v1/search?keywords_only=true&limit=50&q="
	s.served.Deps.Store = database
	for _, reader := range []string{"alice", standbyReader} {
		words := url.QueryEscape("aurora tidewater")
		read["a search under row security for "+reader] = standbySearchAnswer(t, s.limited[database], target+words, reader)
		for _, lists := range []bool{false, true} {
			s.served.Deps.SearchOneKeywordList, s.served.Deps.SearchOneListRestricted = lists, lists
			read[fmt.Sprintf("a search for %s, one keyword list %t", reader, lists)] = standbySearchAnswer(t, s.handler, target+words, reader)
		}
	}
	s.served.Deps.SearchOneKeywordList, s.served.Deps.SearchOneListRestricted = false, false
	api.ServerDetachedForTest(s.served).Wait()
	s.served.Deps.Store = s.database
	return read
}

func (s *standbyStates) save(t *testing.T, rows int) {
	t.Helper()
	texts := make([]string, rows)
	for at := range texts {
		texts[at] = keywordText(1+s.draw.IntN(5), s.draw.IntN(5), 3+s.draw.IntN(60), s.draw)
	}
	apitest.SeedExec(t, s.database, "comments", `insert into comments (issue_key, author, body, created_at)
		select p || '-1', '{"kind":"user","id":"alice"}', text, now() from unnest($1::text[]) text, unnest(array['HOME', 'SIDE']) p`, texts)
	apitest.DrainSearchItems(t, t.Context(), s.database)
}

func (s *standbyStates) joinSegments(t *testing.T) {
	t.Helper()
	for range 9 {
		s.save(t, 2)
		spillSearchIndexes(t, s.database)
	}
	names, err := s.database.SearchIndexNames(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	joined := 0
	for _, name := range names {
		for ran := true; ran; {
			step, err := s.database.CompactSearchIndex(t.Context(), name)
			if err != nil {
				t.Fatalf("join the segments of %s: %v", name, err)
			}
			if ran = step.Ran; ran {
				joined++
			}
		}
	}
	if joined == 0 {
		t.Fatal("control: no segments were joined")
	}
}

func (s *standbyStates) run(t *testing.T, statement string) {
	t.Helper()
	if _, err := s.database.Pool.Exec(t.Context(), statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func (s *standbyStates) change(t *testing.T) {
	t.Helper()
	const target = "/api/v1/comments/"
	comment := apitest.SearchComment(t, s.handler, "HOME-1", "alice", "Aurora over the tidewater mark once more.")
	apitest.SeedExec(t, s.database, "comments changed", `update comments set body = body || ' tidewater aurora' where issue_key = 'SIDE-1' and body like 'aurora aurora%'`)
	apitest.DrainSearchItems(t, t.Context(), s.database)
	if deleted := apitest.DispatchRequest(t, s.handler, http.MethodDelete, target+comment, map[string]any{}, "alice"); deleted.Code != http.StatusOK {
		t.Fatalf("delete the comment: %d %s", deleted.Code, deleted.Body)
	}
	apitest.DrainSearchItems(t, t.Context(), s.database)
}

func (s *standbyStates) writeBesideReads(t *testing.T) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	var readers sync.WaitGroup
	for range 2 {
		readers.Go(func() {
			for ctx.Err() == nil {
				for _, reading := range s.byIndex {
					if _, err := reading.from(ctx, s.standby); err != nil && ctx.Err() == nil && !store.ReadSQLState(err).Is(pgerrcode.SerializationFailure) {
						t.Errorf("the %s beside the primary's writes: %v", reading.name, err)
						return
					}
				}
			}
		})
	}
	for round := range 4 {
		s.save(t, 5)
		spillSearchIndexes(t, s.database)
		s.run(t, fmt.Sprintf(`delete from meaning_vectors where project_key = 'ARM' and id like '%%#x%%' and hashtext(id) & 7 = %d`, round))
		s.run(t, "vacuum meaning_vectors")
		s.run(t, "vacuum search_items")
	}
	s.joinSegments(t)
	stop()
	readers.Wait()
}

func (s *standbyStates) compare(t *testing.T, inMemory bool) {
	t.Helper()
	position, err := flushedPosition(t.Context(), s.database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := awaitReplay(testwait.Context(t), s.database.Pool, s.standby.Pool, position); err != nil {
		t.Fatal(err)
	}
	primary, standby := s.read(t, s.database), s.read(t, s.standby)
	if notes := primary["unwritten notes"]; inMemory == slices.Equal(notes, []string{"0"}) {
		t.Fatalf("control: the primary holds %v notes of rows in an index's memory alone, want some %t", notes, inMemory)
	}
	for _, name := range slices.Sorted(maps.Keys(primary)) {
		if !slices.Equal(primary[name], standby[name]) {
			t.Errorf("%s: the standby reads %.600q, want %.600q as the primary", name, standby[name], primary[name])
		}
	}
	if found := primary["keywords by "+searchkit.SearchBM25IndexForTest]; len(found) == 0 {
		t.Errorf("control: %s finds no row on the primary", searchkit.SearchBM25IndexForTest)
	}
}

// TestAStandbyReadsTheSearchIndexesAsItsPrimaryDoes compares each keyword index, each graph of
// vectors and Dispatch's searches, with and without row security, on a primary and on a standby that
// has replayed the same position: the rows, their order and their scores. It does so for the states
// that an index comes to, with rows in its memory alone, written out, joined and vacuumed, before and
// after the standby starts again.
func TestAStandbyReadsTheSearchIndexesAsItsPrimaryDoes(t *testing.T) {
	t.Parallel()
	s := newStandbyStates(t)
	for _, state := range []struct {
		name     string
		inMemory bool
		come     func(t *testing.T)
	}{
		{"the copy", false, func(*testing.T) {}},
		{"comments saved", true, func(t *testing.T) { s.save(t, 30) }},
		{"a comment saved by the API", true, func(t *testing.T) {
			apitest.SearchComment(t, s.handler, "HOME-1", "alice", "Aurora aurora over the tidewater mark.")
			apitest.DrainSearchItems(t, t.Context(), s.database)
		}},
		{"comments changed and one deleted", true, s.change},
		{"the indexes written out", false, func(t *testing.T) { spillSearchIndexes(t, s.database) }},
		{"comments saved after the write-out", true, func(t *testing.T) { s.save(t, 20) }},
		{"segments joined", false, s.joinSegments},
		{"comments saved after the joins", true, func(t *testing.T) { s.save(t, 15) }},
		{"a vacuum", true, func(t *testing.T) { s.run(t, "vacuum search_items") }},
		{"the standby started again", true, func(step *testing.T) {
			s.save(step, 5)
			s.server.stop(step)
			s.server.start(t)
			s.openStandby(t)
		}},
		{"comments saved after the start", true, func(t *testing.T) { s.save(t, 5) }},
		{"comments saved after a checkpoint", true, func(t *testing.T) {
			s.run(t, "checkpoint")
			s.save(t, 5)
		}},
		{"writes, joins and vacuums beside reads", false, s.writeBesideReads},
	} {
		t.Run(state.name, func(t *testing.T) {
			state.come(t)
			s.compare(t, state.inMemory)
		})
	}
}
