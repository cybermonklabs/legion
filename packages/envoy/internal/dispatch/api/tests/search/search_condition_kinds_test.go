//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func manyPhrasesWorld(t *testing.T) *store.Store {
	t.Helper()
	draw := rand.New(rand.NewPCG(7302, 1001))
	var rows []keywordRow
	add := func(project, kind string, count, strength int) {
		for range count {
			words := strings.TrimSpace(strings.Repeat("aurora tidewater ", strength+draw.IntN(3)))
			rows = append(rows, keywordRow{kind: kind, project: project, text: words + " " + keywordFiller(3+draw.IntN(40), draw), at: keywordRowsEpoch.Add(time.Duration(draw.IntN(40)) * time.Hour)})
		}
	}
	add("PRIV", "comment", contracts.SearchTotalCap+100, 4)
	add("HOME", "issue", 7, 1)
	add("HOME", "ask", 110, 1)
	add("HOME", "message", 125, 1)
	add("HOME", "comment", 950, 1)
	add("HOME", "document", 70, 1)
	return newKeywordListWorld(t, rows, "PRIV", "HOME")
}

// TestAConditionReadKindByKindStopsAtTheTotalAndListsWhatEveryRowGives asks searches whose phrase
// stands in more rows than a total counts. The read takes the kinds one after the other, each up to one
// row more than the total counts, and reads no document where the kinds before hold that many, and both pages that a person turns first, the rest of
// the list and the total are those of every row that the reader may read, scored one by one. A phrase
// that no row holds lists what its words list without the quotes, as such a search always does.
//
// PRIV holds more comments with the phrase than a total counts, all stored before the others and all
// better, and neither reader may read them. So a read that counts a row before it asks whether the
// reader may see it stops among them: then the search of comments alone tells a capped total in place of
// 950, and lists none of its comments from the lookup.
func TestAConditionReadKindByKindStopsAtTheTotalAndListsWhatEveryRowGives(t *testing.T) {
	t.Parallel()
	database := manyPhrasesWorld(t)
	since, until := keywordRowsEpoch.Add(3*time.Hour), keywordRowsEpoch.Add(38*time.Hour)
	readers := map[string]model.Viewer{"a restricted member": readerOf("HOME"), "a full member": {Person: "bob@example.com", Open: true, AnyPrivate: true, Sees: []string{"HOME"}}}
	for _, search := range []struct {
		name         string
		fields       core.SearchParametersFieldsForTest
		kinds        []string
		whole, stops []string
	}{
		{name: "every kind", whole: []string{"issue", "ask", "message", "comment"}, stops: []string{"document"}},
		{name: "every kind of one project", fields: core.SearchParametersFieldsForTest{Project: "HOME"}, whole: []string{"issue", "ask", "message", "comment"}, stops: []string{"document"}},
		{name: "comments", kinds: []string{"comment"}, whole: []string{"comment"}},
		{name: "documents and comments", kinds: []string{"document", "comment"}, whole: []string{"comment"}, stops: []string{"document"}},
		{name: "asks", kinds: []string{"ask"}, whole: []string{"ask"}},
		{name: "between two times", fields: core.SearchParametersFieldsForTest{Since: &since, Until: &until}, whole: []string{"issue", "ask", "message", "comment"}, stops: []string{"document"}},
		{name: "a phrase of no row", fields: core.SearchParametersFieldsForTest{Text: `"tidewater aurora tidewater tidewater"`}, whole: []string{"issue", "ask", "message", "comment", "document"}},
	} {
		for reader, viewer := range readers {
			inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
				name := search.name + ", " + reader
				fields := search.fields
				fields.Viewer = viewer
				if fields.Text == "" {
					fields.Text = `"aurora tidewater"`
				}
				engine, err := core.ReadSearchEngineForTest(ctx, tx, fields.Text)
				if err != nil {
					t.Fatal(err)
				}
				all := slices.DeleteFunc(scoredItems(t, ctx, tx, engine, []string{"HOME"}), func(item scoredItem) bool {
					return len(search.kinds) > 0 && !slices.Contains(search.kinds, item.kind) ||
						fields.Since != nil && (item.written.Before(*fields.Since) || !item.written.Before(*fields.Until))
				})
				parameters := keywordListSearch{name: name, fields: fields, kinds: search.kinds}.parameters(t, oneList)
				today := parameters
				*core.SearchParametersConditionStopsForTest(&today) = false
				if _, _, _, err := core.SearchConditionRowsForTest(ctx, tx, today, engine); err != nil {
					t.Fatalf("%s: read the rows of the condition of every kind at once: %v", name, err)
				}
				left := settingsOfTheTransaction(t, ctx, tx)
				kinds, items, matched, err := core.SearchConditionRowsForTest(ctx, tx, parameters, engine)
				if err != nil {
					t.Fatalf("%s: read the rows of the condition: %v", name, err)
				}
				if after := settingsOfTheTransaction(t, ctx, tx); after != left {
					t.Errorf("%s: the read leaves the settings %s, want those that the read of every kind at once leaves, %s", name, after, left)
				}
				if want := int64(min(len(all), contracts.SearchTotalCap+1)); matched == nil || *matched != want {
					t.Errorf("%s: the read of the condition tells the total %v, want %d", name, matched, want)
				}
				for _, kind := range search.whole {
					held := len(slices.DeleteFunc(slices.Clone(all), func(item scoredItem) bool { return item.kind != kind }))
					if listed := rowsOfKind(kinds, items, kind); len(listed) != held || slices.Contains(listed, "") {
						t.Errorf("%s: the read lists %d rows of kind %s, want all %d", name, len(listed), kind, held)
					}
				}
				for _, kind := range search.stops {
					if listed := rowsOfKind(kinds, items, kind); !slices.Equal(listed, []string{""}) {
						t.Errorf("%s: the read lists %d rows of kind %s, which it has not read to its end, want the mark that the list scans it", name, len(listed), kind)
					}
				}
				read := readKeywordList(t, ctx, tx, parameters)
				if len(all) == 0 {
					*core.SearchParametersTextForTest(&parameters) = strings.ReplaceAll(fields.Text, `"`, "")
					words := readKeywordList(t, ctx, tx, parameters)
					if len(bm25BodyList(words)) == 0 {
						t.Fatalf("%s: the search of the same words without quotes lists nothing, so it tests nothing", name)
					}
					requireSameList(t, name+", which is asked again without its quotes", bm25BodyList(read), bm25BodyList(words))
					return
				}
				requireSameList(t, name, bm25BodyList(read), itemNames(bestItems(all, search.kinds, true)))
				if told := *core.SearchBM25ReadMatchedForTest(&read); told == nil || *told != int64(min(len(all), contracts.SearchTotalCap+1)) {
					t.Errorf("%s: the list tells the total %v, want %d, at most %d", name, told, len(all), contracts.SearchTotalCap+1)
				}
			})
		}
	}
}

func rowsOfKind(kinds, items []string, kind string) (listed []string) {
	for at := range kinds {
		if kinds[at] == kind {
			listed = append(listed, items[at])
		}
	}
	return listed
}

func settingsOfTheTransaction(t *testing.T, ctx context.Context, tx pgx.Tx) (settings string) {
	t.Helper()
	if err := tx.QueryRow(ctx, `select string_agg(name || '=' || setting, ' ' order by name) from pg_settings
		where name ~ '^(enable_|work_mem|max_parallel_workers_per_gather|min_parallel_|parallel_|cpu_)'`).Scan(&settings); err != nil {
		t.Fatalf("read the settings: %v", err)
	}
	return settings
}

// TestTheReadOfOneKindOfAConditionMayTakeWorkers holds the scan of each kind to functions and tables
// that PostgreSQL lets a worker process read, as TestTheLookupOfAConditionMayTakeWorkers does for the
// scan of all kinds. The tests of what the reader may read stand outside that scan, where a function
// that no worker may run costs it nothing.
func TestTheReadOfOneKindOfAConditionMayTakeWorkers(t *testing.T) {
	t.Parallel()
	database, _ := conditionWorld(t)
	since := keywordRowsEpoch
	fields := core.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Text: `"aurora tidewater"`, Project: "HOME", Status: "todo", Author: "alice", Since: &since, Until: &since}
	for _, kind := range core.SearchConditionKindsReadForTest {
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			engine, err := core.ReadSearchEngineForTest(ctx, tx, fields.Text)
			if err != nil {
				t.Fatal(err)
			}
			settings, statement, arguments := core.SearchConditionOfKindForTest(keywordListSearch{fields: fields}.parameters(t, oneList), engine, kind, contracts.SearchTotalCap+1)
			for _, setting := range append(slices.Clip(settings), "set local enable_seqscan = off", "set local min_parallel_table_scan_size = 0") {
				if _, err := tx.Exec(ctx, setting); err != nil {
					t.Fatal(err)
				}
			}
			rows, err := tx.Query(ctx, "explain "+statement, arguments...)
			if err != nil {
				t.Fatal(err)
			}
			plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			if text := strings.Join(plan, "\n"); !strings.Contains(text, "Workers Planned: ") {
				t.Errorf("kind %d: the scan is planned without workers:\n%s", kind, text)
			}
		})
	}
}

// TestTheReadOfOneKindOfAConditionGivesTheSameRowsInAWorker reads each kind three times: in the
// session's own process, with workers for the scan, and whole in a worker, which also asks there what
// the reader may read. All three give the rows of HOME, which both readers may read, and none of PRIV.
func TestTheReadOfOneKindOfAConditionGivesTheSameRowsInAWorker(t *testing.T) {
	t.Parallel()
	database, _ := conditionWorld(t)
	held := map[string]int{"issue": 19, "document": 82, "ask": 122, "comment": 162, "message": 137}
	viewers := map[string]model.Viewer{"a restricted member": readerOf("HOME"), "a full member": {Person: "bob@example.com", Open: true, AnyPrivate: true, Sees: []string{"HOME"}}}
	for reader, viewer := range viewers {
		for _, kind := range core.SearchConditionKindsReadForTest {
			var alone []string
			for _, process := range []struct {
				name     string
				settings []string
			}{
				{"the session's own process", []string{"set local max_parallel_workers_per_gather = 0"}},
				{"workers for the scan", []string{"set local parallel_leader_participation = off"}},
				{"one worker for the whole statement", []string{"set local max_parallel_workers_per_gather = 0", "set local debug_parallel_query = on"}},
			} {
				inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
					name := fmt.Sprintf("%s, %s, %s", reader, core.SearchIndexedKinds[kind], process.name)
					fields := core.SearchParametersFieldsForTest{Viewer: viewer, Text: `"aurora tidewater"`}
					engine, err := core.ReadSearchEngineForTest(ctx, tx, fields.Text)
					if err != nil {
						t.Fatal(err)
					}
					settings, statement, arguments := core.SearchConditionOfKindForTest(keywordListSearch{fields: fields}.parameters(t, oneList), engine, kind, contracts.SearchTotalCap+1)
					for _, setting := range append(slices.Clip(settings), process.settings...) {
						if _, err := tx.Exec(ctx, setting); err != nil {
							t.Fatal(err)
						}
					}
					rows, err := tx.Query(ctx, statement, arguments...)
					if err != nil {
						t.Fatalf("%s: %v", name, err)
					}
					read, err := pgx.CollectRows(rows, pgx.RowTo[string])
					if err != nil {
						t.Fatalf("%s: %v", name, err)
					}
					slices.Sort(read)
					if alone == nil {
						alone = read
					}
					if len(read) != held[core.SearchIndexedKinds[kind]] || !slices.Equal(read, alone) {
						t.Errorf("%s: %d rows, want the %d of HOME, those that the session's own process reads", name, len(read), held[core.SearchIndexedKinds[kind]])
					}
				})
			}
		}
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			asked, err := json.Marshal(viewer)
			if err != nil {
				t.Fatal(err)
			}
			const rule = `select session_content_visible('session ' || n, $1::jsonb), session_clause_visible('session ' || n, $1::jsonb, true) from generate_series(1, 2) n`
			var answers [2]string
			for at, setting := range []string{"off", "on"} {
				if _, err := tx.Exec(ctx, "set local debug_parallel_query = "+setting); err != nil {
					t.Fatal(err)
				}
				if err := tx.QueryRow(ctx, `select string_agg(r::text, ' ') from (`+rule+`) r`, string(asked)).Scan(&answers[at]); err != nil {
					t.Fatalf("%s: ask the session rule with debug_parallel_query %s: %v", reader, setting, err)
				}
			}
			if answers[0] != answers[1] {
				t.Errorf("%s: the session rule answers %s in a worker and %s in the session's own process", reader, answers[1], answers[0])
			}
		})
	}
}

// TestAConditionReadKindByKindOpensEachWordListOnce reads a phrase whose words stand in long word lists
// of every kind, and that few rows meet, so no kind is left out. All kinds together open no more pages
// of those lists than the read of every kind at once.
//
// Negative control: with the kind hidden from the indexes, each kind tests the phrase on the rows of
// every kind, and the kinds together open more pages than the read of every kind at once.
func TestAConditionReadKindByKindOpensEachWordListOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedExec(t, database, "rows of every kind with long word lists", `insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
		select k.kind, 'long' || n, 'HOME', now(), k.kind, 'long' || n, 'aurora tidewater', to_tsvector('english', 'tidewater ' || w.text || ' aurora')
		  from unnest($1::text[]) k(kind) cross join generate_series(1, 30) n
		 cross join lateral (select string_agg(md5(k.kind || n || ' ' || m), ' ') as text from generate_series(1, 600) m) w`, keywordListKinds)
	apitest.SeedExec(t, database, "every row in the index by words itself", `select gin_clean_pending_list('search_items_search')`)
	apitest.SeedExec(t, database, "their statistics", "analyze search_items")
	fields := core.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Text: `"aurora tidewater"`}
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		if _, err := tx.Exec(ctx, "set local max_parallel_workers = 0"); err != nil {
			t.Fatal(err)
		}
		engine, err := core.ReadSearchEngineForTest(ctx, tx, fields.Text)
		if err != nil {
			t.Fatal(err)
		}
		opened := func(read func() error) int64 {
			t.Helper()
			var pages [2]int64
			for at := range pages {
				if err := tx.QueryRow(ctx, `select pg_stat_get_xact_blocks_fetched(reltoastrelid) from pg_class where oid = 'search_items'::regclass`).Scan(&pages[at]); err != nil {
					t.Fatal(err)
				}
				if at == 0 {
					if err := read(); err != nil {
						t.Fatal(err)
					}
				}
			}
			return pages[1] - pages[0]
		}
		parameters := keywordListSearch{fields: fields}.parameters(t, oneList)
		lookup := func(stops bool) int64 {
			t.Helper()
			*core.SearchParametersConditionStopsForTest(&parameters) = stops
			return opened(func() error {
				_, _, _, err := core.SearchConditionRowsForTest(ctx, tx, parameters, engine)
				return err
			})
		}
		once, byKind := lookup(false), lookup(true)
		if once < 150 {
			t.Fatalf("the read of every kind at once opens %d pages of long word lists, want one or more for each of the 150 rows", once)
		}
		if byKind > once {
			t.Errorf("the kinds one by one open %d pages of long word lists and every kind at once %d, want no more", byKind, once)
		}
		control := int64(0)
		for _, kind := range core.SearchConditionKindsReadForTest {
			settings, statement, arguments := core.SearchConditionOfKindForTest(parameters, engine, kind, contracts.SearchTotalCap+1)
			for _, setting := range settings {
				if _, err := tx.Exec(ctx, setting); err != nil {
					t.Fatal(err)
				}
			}
			statement = strings.Replace(statement, "where s.kind = ", "where s.kind || '' = ", 1)
			control += opened(func() error { _, err := tx.Exec(ctx, statement, arguments...); return err })
		}
		if control <= once {
			t.Errorf("with the kind hidden from the indexes the kinds open %d pages, no more than the %d of every kind at once, so the pages cannot tell the two apart", control, once)
		}
	})
}

type conditionReadsAhead struct {
	*storetest.StatementRecorder
	by, ahead, reads, counts atomic.Int64
}

func (d *conditionReadsAhead) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	switch {
	case strings.HasPrefix(data.SQL, "select s.item\n  from (select s.kind"):
		d.reads.Add(1)
		d.ahead.Add(d.by.Load())
	case strings.HasPrefix(data.SQL, "select count(*) from (select 1 "):
		d.counts.Add(1)
	}
	return d.StatementRecorder.TraceQueryStart(ctx, conn, data)
}

// TestAConditionReadKindByKindEndsWithItsSearch moves the server's clock on at the read of each kind, as
// if the read took that long. Where the kinds together fit in the search's time, the search answers.
// Where they do not, no further kind is read and the search says that its time ran out: it never answers
// with the kinds that it had read by then. The status comments are counted after the comments are read,
// with what is then left of the same time, so a search whose time ended there does not start the count.
func TestAConditionReadKindByKindEndsWithItsSearch(t *testing.T) {
	t.Parallel()
	ahead := &conditionReadsAhead{StatementRecorder: &storetest.StatementRecorder{}}
	options := serverOnLists(oneList)
	options.Tracer = ahead
	start := time.Now()
	options.Clock = clocktest.WithNow(clock.Real(), func() time.Time { return start.Add(time.Duration(ahead.ahead.Load())) })
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	apitest.CreateInteractionIssue(t, handler, "HOME", "aurora tidewater", "")
	apitest.DrainSearchItems(t, t.Context(), database)
	bound, kinds := api.ServerStatementBoundForTest(served), int64(len(core.SearchConditionKindsReadForTest))
	for _, search := range []struct {
		name                  string
		takes                 time.Duration
		reads, counts, status int64
	}{
		{"kinds that fit in the search's time", bound / 8, kinds, 1, http.StatusOK},
		{"kinds that take longer than the search has", bound / 2, 2, 0, http.StatusServiceUnavailable},
		{"a search whose time ends while it reads the comments", 2 * bound / 7, 4, 0, http.StatusServiceUnavailable},
	} {
		ahead.by.Store(int64(search.takes))
		ahead.reads.Store(0)
		ahead.counts.Store(0)
		response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?"+apitest.Keywords(`"aurora tidewater"`).Encode(), "alice", ""))
		if reads := ahead.reads.Load(); reads != search.reads {
			t.Errorf("%s: the search read %d kinds, want %d", search.name, reads, search.reads)
		}
		if counts := ahead.counts.Load(); counts != search.counts {
			t.Errorf("%s: the search counted the status comments %d times, want %d", search.name, counts, search.counts)
		}
		requireBoundedAnswer(t, search.name, response, int(search.status), false)
	}
}
