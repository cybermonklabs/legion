//go:build testhooks

package search_test

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apisearch "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type mainMeaningStatements struct {
	Settings   []string          `json:"settings"`
	Cut        string            `json:"cut"`
	Statements map[string]string `json:"statements"`
}

func readMainMeaningStatements(t *testing.T) mainMeaningStatements {
	t.Helper()
	file, err := os.Open("testdata/search-meaning-main.json.gz")
	if err != nil {
		t.Fatalf("open main's statements: %v", err)
	}
	defer file.Close()
	unzipped, err := gzip.NewReader(file)
	if err != nil {
		t.Fatalf("unzip main's statements: %v", err)
	}
	var read mainMeaningStatements
	if err := json.NewDecoder(unzipped).Decode(&read); err != nil {
		t.Fatalf("decode main's statements: %v", err)
	}
	return read
}

func (m mainMeaningStatements) statement(t *testing.T, name string) string {
	t.Helper()
	text, ok := m.Statements[name]
	if !ok {
		t.Fatalf("main's statements hold no %q", name)
	}
	return strings.ReplaceAll(text, "select x.text from document_block_texts x", "select x.text from document_block_history x")
}

func (m mainMeaningStatements) statementAt(t *testing.T, name string, cut asof.Cut) string {
	t.Helper()
	text := m.statement(t, name)
	if !strings.Contains(text, m.Cut) {
		t.Fatalf("main's statement %q does not hold the cut %s it was printed with", name, m.Cut)
	}
	bound, err := asof.Bind(strings.ReplaceAll(text, m.Cut, cut.Literal()), cut)
	if err != nil {
		t.Fatalf("bind main's statement %q to the cut: %v", name, err)
	}
	return bound
}

var mainReadingCopiesSwaps = [][2]string{
	{"1 - (e.embedding <=> $9::vector) as r\n        from embeddings e\n",
		"1 - (mv.embedding <=> $9::vector::halfvec(1536)) as r\n        from embeddings e\n        join meaning_vectors mv on mv.project_key = e.project_key and mv.kind = e.kind and mv.id = e.id and mv.model = e.model\n"},
	{"x.embedding <=> $9::vector as distance\n                from embeddings x\n",
		"mv.embedding <=> $9::vector::halfvec(1536) as distance\n                from embeddings x\n                join meaning_vectors mv on mv.project_key = x.project_key and mv.kind = x.kind and mv.id = x.id and mv.model = x.model\n"},
	{"order by x.embedding <=> $9::vector\n", "order by mv.embedding <=> $9::vector::halfvec(1536)\n"},
}

func mainReadingCopies(t *testing.T, name, text string) string {
	t.Helper()
	for _, swap := range mainReadingCopiesSwaps {
		text = strings.ReplaceAll(text, swap[0], swap[1])
	}
	if strings.Contains(text, "e.embedding <=> $9::vector) as r") || strings.Contains(text, "x.embedding <=>") {
		t.Fatalf("main's statement %q still ranks a text by its vector in embeddings after the swaps to its copy", name)
	}
	return text
}

const (
	asOfMeaningWord       = "meridian"
	asOfMeaningLarge      = "HARB"
	asOfMeaningSmall      = "QUAY"
	asOfMeaningHidden     = "VALT"
	asOfMeaningArc        = "2"
	asOfMeaningUnreached  = 900
	asOfMeaningSmallAlone = "carol@example.com"
)

var (
	asOfMeaningBase      = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	asOfMeaningExactRead = []string{"set local enable_indexscan = off", "set local enable_seqscan = on", "set local enable_sort = on"}
)

type asOfMeaningRows struct {
	project              string
	first, last, windows int
	axis                 string
	nearest, spread      float64
}

func (r asOfMeaningRows) write(t *testing.T, database *store.Store) {
	t.Helper()
	const author = `jsonb_build_object('kind', 'user', 'id', case when n % 20 = 0 then 'bob' else 'alice' end)`
	at := `$4::timestamptz + make_interval(mins => n % ` + strconv.Itoa(asOfMeaningUnreached) + `)`
	const word = `case when n % 10 = 0 then 'Meridian' else 'Harbour' end`
	apitest.SeedExec(t, database, r.project+"'s issues", `
		insert into issues (key, project_key, number, title, status, created_by, rank, last_seq, created_at, updated_at)
		select $1 || '-' || n, $1, n, `+word+` || ' ledger ' || n, 'todo', `+author+`, lpad(n::text, 20, '0'), 3, `+at+`, `+at+`
		  from generate_series($2::int, $3::int) n`, r.project, r.first, r.last, asOfMeaningBase)
	apitest.SeedExec(t, database, r.project+"'s questions", `
		insert into asks (issue_key, author, question, created_at)
		select $1 || '-' || n, `+author+`, `+word+` || ' gauge ' || n || '?', `+at+`
		  from generate_series($2::int, $3::int) n`, r.project, r.first, r.last, asOfMeaningBase)
	similarity := `$5::float8 - $6::float8 * ((i.number - $3) * $4 + w)::float8 / (($7 - $3 + 1) * $4)`
	vector := apitest.PairVectorSQL("1", r.axis, similarity)
	identity := walkTwinEmbedder{}.Identity()
	apitest.SeedExec(t, database, "the vectors of "+r.project+"'s issues", `
		update embeddings e set embedded_hash = e.content_hash, model = $2, embedded_at = now(), embedding = `+vector+`
		  from issues i cross join (values (1)) as one(w)
		 where i.project_key = $1 and i.number between $3::int and $7::int and e.kind = 'issue' and e.id = i.key`,
		r.project, identity, r.first, 1, r.nearest, r.spread, r.last)
	apitest.SeedExec(t, database, "the ask_part windows of "+r.project, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		select 'ask_part', 'ask/' || k.id || '#b' || w, 'a window', md5(k.id::text || w), md5(k.id::text || w), $2,
		       `+vector+`, now(), array['b' || w]
		  from asks k join issues i on i.key = k.issue_key cross join generate_series(1, $4::int) w
		 where i.project_key = $1 and i.number between $3::int and $7::int
		 order by i.number, w`,
		r.project, identity, r.first, r.windows, r.nearest, r.spread, r.last)
}

func asOfMeaningFilled(t *testing.T) storetest.Filled {
	t.Helper()
	return storetest.Filled{
		Key: "a large, a small and a hidden project whose nearest readable windows no walk of embeddings reaches",
		Fill: func(ctx context.Context, database *store.Store) error {
			options := hiddenRowsServerOptions(t, database)
			options.Embedder, options.SearchItemsWorkerRuns = walkTwinEmbedder{}, false
			handler, deps, served, stop := testserver.NewStoppableTestServer(t, options)
			defer func() {
				stop()
				(*api.ServerReadWorkersForTest(served)).Wait()
			}()
			apitest.CreateTestProject(t, handler, asOfMeaningLarge, asOfMeaningSmall, asOfMeaningHidden)
			setTableTriggers(t, ctx, database, "embeddings", "disable", "meaning_vectors_insert", "meaning_vectors_update")
			withEmbeddingsGraphsBuiltAfter(t, ctx, database, func() {
				for _, rows := range []asOfMeaningRows{
					{asOfMeaningLarge, 1, 120, 10, asOfMeaningArc, 0.60, 0.30},
					{asOfMeaningSmall, 1, 20, 1, asOfMeaningArc, 0.5907, 0.30},
					{asOfMeaningHidden, 1, 40, 1, asOfMeaningArc, 0.99, 0.38},
					{asOfMeaningHidden, 41, 120, 1, "500 + i.number", 0.90, 0.10},
					{asOfMeaningLarge, asOfMeaningUnreached + 1, asOfMeaningUnreached + 4, 1, "i.number - 800", 0.80, 0.02},
					{asOfMeaningSmall, asOfMeaningUnreached + 1, asOfMeaningUnreached + 2, 1, "i.number - 700", 0.79, 0.02},
				} {
					rows.write(t, database)
				}
			})
			setTableTriggers(t, ctx, database, "embeddings", "enable", "meaning_vectors_insert", "meaning_vectors_update")
			apitest.FillMeaningVectors(t, ctx, database)
			if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatalf("make the meaning_vectors partitions of the projects: %v", err)
			}
			apitest.SeedExec(t, database, "each ask a question", `update asks set kind = 'question'`)
			apitest.SeedExec(t, database, "each question answered", `select by_hand.settle(id, 'answered', '{"text":"Settled."}') from asks`)
			apitest.SeedExec(t, database, "a few comments", `insert into comments (issue_key, author, body)
				select key, '{"kind":"user","id":"alice"}', 'Meridian remark on ' || key from issues where number <= 5`)
			apitest.SeedExec(t, database, "a few documents", `insert into artifacts (project_key, issue_key, slug, name, kind, created_by)
				select project_key, key, 'chart-' || lower(key), 'Chart ' || key || '.md', 'doc', '{"kind":"user","id":"alice"}' from issues where number <= 5`)
			apitest.SeedExec(t, database, "the documents' text", `insert into artifact_versions (artifact_id, number, markdown, authors)
				select id, 1, '# Chart' || E'\n\nMeridian chart of ' || issue_key || E'.\n', '[]' from artifacts where slug like 'chart-%'`)
			apitest.SeedExec(t, database, "the comments' and documents' windows", `
				insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
				select w.kind, w.id, 'a window', md5(w.id), md5(w.id), $1, `+apitest.PairVectorSQL("1", "3 + w.n::int", "0.4 + 0.001 * w.n")+`, now(), array['b1']
				  from (select o.*, row_number() over (order by o.id) as n from (
				          select 'comment_block' as kind, 'comment/' || id || '#b1' as id from comments
				          union all select 'document_block', id::text || '#b1' from artifacts where slug like 'chart-%') o) w`, walkTwinEmbedder{}.Identity())
			apitest.SeedExec(t, database, "each item's event, from which the fill makes its text at a past time", `
				insert into events (issue_key, seq, type, actor, payload, notify, created_at)
				select p.issue_key, p.seq, p.type, p.author, p.payload - 'search', false, p.created_at
				  from (select key as issue_key, 1 as seq, 'issue.created' as type, created_by as author, to_jsonb(issues) as payload, created_at from issues
				        union all select issue_key, 2, 'ask.opened', author, to_jsonb(asks), created_at from asks
				        union all select issue_key, 3, 'comment.created', author, to_jsonb(comments), created_at from comments) p
				 order by p.seq, p.issue_key`)
			testserver.MakeProjectPrivate(t, database, deps, asOfMeaningHidden)
			testserver.SeedMember(t, database, deps, walkTwinReader, "full", "")
			testserver.SeedMember(t, database, deps, asOfMeaningSmallAlone, "restricted", asOfMeaningSmall)
			testserver.AwaitBackgroundWrites(t, served)
			apitest.DrainThenAnalyze(t, ctx, database, "analyze")
			return nil
		},
	}
}

type asOfMeaningMode struct {
	handler  http.Handler
	served   *api.ServerForTest
	tracer   *forcedWalkTracer
	fillDone bool
}

func openAsOfMeaning(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Reopened(t, storetest.OpenFilled(t, asOfMeaningFilled(t)), func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["enable_seqscan"] = "off"
		config.ConnConfig.RuntimeParams["enable_sort"] = "off"
	})
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
	return database
}

func newAsOfMeaningMode(t *testing.T, database *store.Store, done bool) *asOfMeaningMode {
	t.Helper()
	apitest.SeedExec(t, database, "whether the meaning vector fill is done", `update meaning_vectors_fill set done = $1`, done)
	options := hiddenRowsServerOptions(t, database)
	mode := &asOfMeaningMode{tracer: &forcedWalkTracer{}, fillDone: done}
	options.Embedder, options.Tracer = walkTwinEmbedder{}, mode.tracer
	mode.handler, _, _, mode.served = testserver.NewRegisteredTestServer(t, options)
	return mode
}

func asOfMeaningEachMode(t *testing.T, hold func(t *testing.T, database *store.Store, mode *asOfMeaningMode)) {
	t.Helper()
	for _, row := range []struct {
		name string
		done bool
	}{{"the fill done", true}, {"the fill not done", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := openAsOfMeaning(t)
			hold(t, database, newAsOfMeaningMode(t, database, row.done))
		})
	}
}

func asOfMeaningCut(t *testing.T, database *store.Store, served *api.ServerForTest) asof.Cut {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, served)
	testserver.SafeHorizon(t, served)
	cut := apitest.DatabaseCut(t, database)
	apitest.FillTextVersionsPast(t, database, cut)
	return cut
}

func (m *asOfMeaningMode) send(t *testing.T, method, target string, body any, reader string) (string, []forcedWalkSent) {
	t.Helper()
	api.ServerDetachedForTest(m.served).Wait()
	m.tracer.take()
	response := apitest.WantStatus(t, method+" "+target+" as "+reader, apitest.DispatchRequest(t, m.handler, method, target, body, reader), http.StatusOK)
	api.ServerDetachedForTest(m.served).Wait()
	sent := m.tracer.take()
	pages, ranks, exported, past := map[uint32]bool{}, map[uint32]bool{}, false, strings.Contains(target, "as_of=")
	for _, statement := range sent {
		exported = exported || statement.sql == searchkit.MeaningArmsExportSQLForTest
		if strings.Contains(statement.sql, asOfMeaningPage) {
			pages[statement.pid] = true
		}
		if asOfMeaningRanks(statement.sql) {
			ranks[statement.pid] = true
		}
	}
	if shared := !past && exported; method == http.MethodGet && (len(pages) > 1 || (len(ranks) > 1 && !shared)) {
		t.Errorf("%s %s ranked on %d connections, its page on %d, and exported its snapshot: %t; want one, or for a search of the present its page on one and its meaning queue's helpers on the snapshot it exported",
			method, target, len(ranks), len(pages), exported)
	}
	return response.Body.String(), sent
}

const asOfMeaningPage = "kinds as (select * from ("

func asOfMeaningRanks(statement string) bool {
	return strings.Contains(statement, asOfMeaningPage) || strings.HasPrefix(statement, "/* meaning ")
}

func asOfMeaningSent(t *testing.T, what string, sent []forcedWalkSent, holds string) forcedWalkSent {
	t.Helper()
	var found []forcedWalkSent
	for _, statement := range sent {
		if strings.Contains(statement.sql, holds) {
			found = append(found, statement)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s sent %d statements holding %q, want one", what, len(found), holds)
	}
	return found[0]
}

func asOfMeaningLines(results []displaymodel.SearchResult, total, reachable int, capped bool) []string {
	lines := []string{fmt.Sprintf("total=%d reachable=%d capped=%t", total, reachable, capped)}
	for _, result := range results {
		lines = append(lines, fmt.Sprintf("%s %s %.12f %s %q %s", result.Kind, result.ID, result.Rank, core.DerefForTest(result.BlockID), result.Snippet, result.Href))
	}
	return lines
}

func (m *asOfMeaningMode) mark() string {
	if !m.fillDone {
		return contracts.SearchDegradedEmbedderUnavailable
	}
	return ""
}

func asOfMeaningAnswer(t *testing.T, target, body, mark string) (lines, items []string) {
	t.Helper()
	var results []displaymodel.SearchResult
	var total, reachable int
	var capped bool
	var degraded string
	if strings.HasPrefix(target, "/api/v2/") {
		var page apisearch.SearchResultsV2ForTest
		if err := json.Unmarshal([]byte(body), &page); err != nil {
			t.Fatalf("decode the answer of %s: %v", target, err)
		}
		results, total, reachable, capped, degraded = page.Items, page.Total, page.Reachable, page.TotalCapped, page.Degraded
	} else {
		var found displaymodel.SearchResponse
		if err := json.Unmarshal([]byte(body), &found); err != nil {
			t.Fatalf("decode the answer of %s: %v", target, err)
		}
		results, total, reachable, capped, degraded = found.Results, found.Total, found.Reachable, found.TotalCapped, found.Degraded
	}
	if degraded != mark {
		t.Errorf("%s answered degraded %q, want %q", target, degraded, mark)
	}
	for _, result := range results {
		items = append(items, result.Kind+" "+result.ID)
	}
	return asOfMeaningLines(results, total, reachable, capped), items
}

var asOfMeaningParameter = regexp.MustCompile(`\$(\d+)`)

func asOfMeaningBound(statement string, arguments []any) []any {
	last := 0
	for _, found := range asOfMeaningParameter.FindAllStringSubmatch(statement, -1) {
		number, _ := strconv.Atoi(found[1])
		last = max(last, number)
	}
	return arguments[:min(last, len(arguments))]
}

func asOfMeaningQuery[T any](t *testing.T, database *store.Store, what, statement string, arguments []any, settings []string, read func(rows pgx.Rows) (T, error)) T {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Snapshot(ctx)
	if err != nil {
		t.Fatalf("begin %s: %v", what, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %s: %v", what, setting, err)
		}
	}
	rows, err := tx.Query(ctx, statement, arguments...)
	if err != nil {
		t.Fatalf("run %s: %v", what, err)
	}
	defer rows.Close()
	answer, err := read(rows)
	if err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	return answer
}

func asOfMeaningCounted(t *testing.T, database *store.Store, what string, sent []forcedWalkSent, arguments []any) []any {
	t.Helper()
	for _, count := range sent {
		if !strings.HasPrefix(count.sql, bm25CountSQLStart) {
			continue
		}
		last := len(arguments) - 1
		if _, number := arguments[last].(int64); !number {
			t.Fatalf("%s bound %T as its page's last argument, want the number of matches", what, arguments[last])
		}
		arguments[last] = asOfMeaningQuery(t, database, what+"'s count", count.sql, forcedWalkArgs(count.args), nil, func(rows pgx.Rows) (int64, error) {
			return pgx.CollectExactlyOneRow(rows, pgx.RowTo[int64])
		})
	}
	return arguments
}

func asOfMeaningRequireSame(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s answered\n  %s\nwhere main's statement answers\n  %s", what, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func asOfMeaningRequireControl(t *testing.T, what string, main, exact []string) {
	t.Helper()
	if slices.Equal(main, exact) {
		t.Errorf("control: %s: an exact read of main's arms answers what their walk does, so the comparison would pass an exact read:\n  %s", what, strings.Join(main, "\n  "))
		return
	}
	first := 0
	for first < min(len(main), len(exact)) && main[first] == exact[first] {
		first++
	}
	of := func(lines []string) string {
		if first < len(lines) {
			return lines[first]
		}
		return "no row"
	}
	t.Logf("control: %s: main's walk and an exact read of its arms part at row %d: %s against %s", what, first, of(main), of(exact))
}

type asOfMeaningForm struct {
	name, target, main, shape string
}

func (f asOfMeaningForm) words(t *testing.T) string {
	t.Helper()
	target, err := url.Parse(f.target)
	if err != nil {
		t.Fatal(err)
	}
	return target.Query().Get("q")
}

func asOfMeaningForms() []asOfMeaningForm {
	v1 := fmt.Sprintf("/api/v1/search/results?q=%s&limit=%d", asOfMeaningWord, apisearch.SearchMaxLimitForTest)
	large := "&project=" + asOfMeaningLarge
	forms := []asOfMeaningForm{
		{"every project", v1, "past every all ranked", searchkit.SearchShapeMeaningAsOfForTest},
		{"one project", v1 + large, "past scoped all ranked", searchkit.SearchShapeMeaningAsOfScopedForTest},
		{"every project, by one author", v1 + "&author=alice", "past every all whole", searchkit.SearchShapeMeaningAsOfForTest},
		{"one project, by one author", v1 + "&author=alice" + large, "past scoped all whole", searchkit.SearchShapeMeaningAsOfScopedForTest},
	}
	for index, kind := range searchkit.SearchIndexedKinds {
		if searchkit.SearchMeaningUnindexedKindsForTest&(1<<index) != 0 {
			continue
		}
		only := v1 + "&kind=" + kind
		forms = append(forms,
			asOfMeaningForm{"every project, " + kind + " alone", only, "past every " + kind + " ranked", searchkit.SearchShapeMeaningAsOfForTest},
			asOfMeaningForm{"one project, " + kind + " alone", only + large, "past scoped " + kind + " ranked", searchkit.SearchShapeMeaningAsOfScopedForTest})
	}
	return forms
}

func requireMainsSearches(t *testing.T) {
	t.Helper()
	main := readMainMeaningStatements(t)
	asOfMeaningEachMode(t, func(t *testing.T, database *store.Store, mode *asOfMeaningMode) {
		cut := asOfMeaningCut(t, database, mode.served)
		for _, form := range asOfMeaningForms() {
			t.Run(form.name, func(t *testing.T) {
				target, statement := testserver.WithAsOf(t, form.target, cut), main.statementAt(t, form.main, cut)
				body, sent := mode.send(t, http.MethodGet, target, nil, walkTwinReader)
				mark := mode.mark()
				got, items := asOfMeaningAnswer(t, target, body, mark)
				if mark != "" {
					alone := target + "&keywords_only=true"
					words, _ := mode.send(t, http.MethodGet, alone, nil, walkTwinReader)
					if _, wordItems := asOfMeaningAnswer(t, alone, words, ""); len(items) == 0 || !slices.Equal(items, wordItems) {
						t.Errorf("%s answered the items %v, want the items %v that its words alone answer", form.name, items, wordItems)
					}
					return
				}
				arguments := asOfMeaningBound(statement, asOfMeaningCounted(t, database, form.name, sent, forcedWalkArgs(asOfMeaningSent(t, form.name, sent, asOfMeaningPage).args)))
				read := func(text string, settings []string) []string {
					found := asOfMeaningQuery(t, database, form.name, text, arguments, settings, func(rows pgx.Rows) (displaymodel.SearchResponse, error) {
						return searchkit.ScanSearchRowsForTest(rows, form.words(t), apisearch.SearchMaxLimitForTest, 0, false)
					})
					return asOfMeaningLines(found.Results, found.Total, found.Reachable, found.TotalCapped)
				}
				exactly := slices.Concat(main.Settings, asOfMeaningExactRead)
				walked, exact := read(statement, main.Settings), read(statement, exactly)
				asOfMeaningRequireSame(t, form.name, got, read(mainReadingCopies(t, form.main, statement), exactly))
				asOfMeaningRequireControl(t, form.name, walked, exact)
				if shape := asOfMeaningShape(t, database, body); shape != form.shape {
					t.Errorf("%s: the search's record names the shape %q, want main's %q", form.name, shape, form.shape)
				}
			})
		}
	})
}

// TestASearchByMeaningAtAPastTimeAnswersMainsRows holds a search at a past time to the statements
// of main at c5904af7a3be728937e9398c1401ee722404fd7e: testdata/search-meaning-main.json.gz is what a
// program built from that commit's own package printed. Each is run on the database the server
// searches, with the values the server bound, its arms read exactly and each text's distance taken
// from its copy in meaning_vectors, as a search at a past time ranks, and answers are compared whole:
// rows, order, total and reachable. Such a search compares every text, so it finds the nearest
// windows that main's walk leaves out. The control, on main's statement as it stands, shows that the
// walk does leave them out.
//
// In each kind's graph of embeddings, the readable windows nearest the query are out of a walk's
// reach: each lies on an axis of its own, and every node near one keeps its links for the 80 windows
// of the hidden project nearer to it, so no node links to it. Every other readable window lies on
// one arc that a walk follows whole. The connections have sequential scans and sorts off, since over
// so few rows the planner would read the whole table and sort it in place of a walk.
//
// A search at a past time reads on a second connection, so it exports its snapshot; a search of the
// present exports it for the helpers of its meaning queue, and ranks its page on one connection. While
// the meaning_vectors fill is not done, a search at a past time is marked embedder_unavailable and
// answers the items that the same search with keywords_only answers.
func TestASearchByMeaningAtAPastTimeAnswersMainsRows(t *testing.T) {
	t.Parallel()
	requireMainsSearches(t)
}

func asOfMeaningShape(t *testing.T, database *store.Store, body string) string {
	t.Helper()
	var recorded struct {
		SearchID string `json:"search_id"`
	}
	if err := json.Unmarshal([]byte(body), &recorded); err != nil {
		t.Fatal(err)
	}
	return oneSearchRecord(t, database, "id = $1::uuid", recorded.SearchID).Shape
}

// TestASearchByMeaningNamesNoHiddenRow holds what a search by meaning owes a reader. Windows of the
// hidden project are nearer the query than every readable one, so which readable items a read finds
// can depend on them; none of them is returned, offered or counted. While the meaning_vectors fill
// is not done, each search answers by its words alone, marked embedder_unavailable, and the
// related-item check is held only once the fill is done, since it offers the items of other projects
// by meaning alone.
//
// The reader of the small project alone is answered items of it and no other, every one of them at
// the present, with a total of that many; the control is the owner of the hidden project, whom the
// same requests answer more than those, a hidden item among them.
func TestASearchByMeaningNamesNoHiddenRow(t *testing.T) {
	t.Parallel()
	itemsOf := func(t *testing.T, database *store.Store, project string) map[string][]string {
		t.Helper()
		items := map[string][]string{}
		rows, err := database.Pool.Query(t.Context(), `
			select 'issue', key from issues where project_key = $1
			union all select 'ask', k.id::text from asks k join issues i on i.key = k.issue_key where i.project_key = $1`, project)
		if err != nil {
			t.Fatal(err)
		}
		var kind, id string
		if _, err := pgx.ForEachRow(rows, []any{&kind, &id}, func() error {
			items[kind] = append(items[kind], kind+" "+id)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return items
	}
	asOfMeaningEachMode(t, func(t *testing.T, database *store.Store, mode *asOfMeaningMode) {
		small, hidden := itemsOf(t, database, asOfMeaningSmall), itemsOf(t, database, asOfMeaningHidden)
		among := func(items, of []string) bool {
			return slices.ContainsFunc(items, func(item string) bool { return slices.Contains(of, item) })
		}
		cut := asOfMeaningCut(t, database, mode.served)
		for _, kind := range []string{"issue", "ask"} {
			present := fmt.Sprintf("/api/v1/search/results?q=%s&kind=%s&limit=%d", asOfMeaningWord, kind, apisearch.SearchMaxLimitForTest)
			for _, search := range []struct {
				name, target string
				whole        bool
			}{{kind, present, mode.fillDone}, {kind + " at a past time", testserver.WithAsOf(t, present, cut), false}} {
				t.Run(search.name, func(t *testing.T) {
					read := func(reader string) (string, []string) {
						body, _ := mode.send(t, http.MethodGet, search.target, nil, reader)
						lines, items := asOfMeaningAnswer(t, search.target, body, mode.mark())
						return lines[0], items
					}
					counted, items := read(asOfMeaningSmallAlone)
					want := fmt.Sprintf("total=%[1]d reachable=%[1]d capped=false", len(items))
					if counted != want || len(items) == 0 || slices.ContainsFunc(items, func(item string) bool { return !slices.Contains(small[kind], item) }) {
						t.Errorf("the reader of %s alone was answered %s and %v; want %s and no %s but its own", asOfMeaningSmall, counted, items, want, kind)
					}
					if search.whole && len(items) != len(small[kind]) {
						t.Errorf("the reader of %s alone was answered %d of its %d %ss: %v", asOfMeaningSmall, len(items), len(small[kind]), kind, items)
					}
					if _, items := read(walkTwinReader); among(items, hidden[kind]) {
						t.Errorf("the reader of %s and %s was answered a %s of %s: %v", asOfMeaningLarge, asOfMeaningSmall, kind, asOfMeaningHidden, items)
					}
					if owned, items := read("alice"); owned == want || !among(items, hidden[kind]) {
						t.Errorf("control: the owner of %s was answered %s and %v, want more, with a %s of it", asOfMeaningHidden, owned, items, kind)
					}
				})
			}
		}
		if !mode.fillDone {
			return
		}
		t.Run("the check of "+asOfMeaningSmall, func(t *testing.T) {
			offered := func(reader string) []string {
				body, _ := mode.send(t, http.MethodPost, "/api/v1/projects/"+asOfMeaningSmall+"/related",
					map[string]any{"title": "Meridian ledger", "text": "Meridian ledger."}, reader)
				var made displaymodel.Suggestions
				if err := json.Unmarshal([]byte(body), &made); err != nil {
					t.Fatal(err)
				}
				var items []string
				for _, item := range slices.Concat(made.Related, made.OtherProjects) {
					items = append(items, item.Kind+" "+item.ID)
				}
				if len(made.Related) == 0 || made.Search != searchkit.RelatedMeaningAndKeywords {
					t.Errorf("the check as %s offers %v, searched by %s; want related items by meaning and keywords", reader, items, made.Search)
				}
				return items
			}
			every := slices.Concat(hidden["issue"], hidden["ask"])
			for _, reader := range []string{asOfMeaningSmallAlone, walkTwinReader} {
				if items := offered(reader); among(items, every) {
					t.Errorf("the check offers %s, who may not read %s, an item of it: %v", reader, asOfMeaningHidden, items)
				}
			}
			if items := offered("alice"); !among(items, every) {
				t.Errorf("control: the check offers the owner of %s %v, want an item of it", asOfMeaningHidden, items)
			}
		})
	})
}
