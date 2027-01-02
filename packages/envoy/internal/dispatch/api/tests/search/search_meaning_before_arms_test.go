//go:build testhooks

package search_test

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apisearch "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
	return text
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
	beforeArmsWord       = "meridian"
	beforeArmsLarge      = "HARB"
	beforeArmsSmall      = "QUAY"
	beforeArmsHidden     = "VALT"
	beforeArmsArc        = "2"
	beforeArmsUnreached  = 900
	beforeArmsSmallAlone = "carol@example.com"
)

var (
	beforeArmsBase      = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	beforeArmsExactRead = []string{"set local enable_indexscan = off", "set local enable_seqscan = on", "set local enable_sort = on"}
)

type beforeArmsRows struct {
	project              string
	first, last, windows int
	axis                 string
	nearest, spread      float64
}

func (r beforeArmsRows) write(t *testing.T, database *store.Store) {
	t.Helper()
	const author = `jsonb_build_object('kind', 'user', 'id', case when n % 20 = 0 then 'bob' else 'alice' end)`
	at := `$4::timestamptz + make_interval(mins => n % ` + strconv.Itoa(beforeArmsUnreached) + `)`
	const word = `case when n % 10 = 0 then 'Meridian' else 'Harbour' end`
	apitest.SeedExec(t, database, r.project+"'s issues", `
		insert into issues (key, project_key, number, title, status, created_by, rank, last_seq, created_at, updated_at)
		select $1 || '-' || n, $1, n, `+word+` || ' ledger ' || n, 'todo', `+author+`, lpad(n::text, 20, '0'), 4, `+at+`, `+at+`
		  from generate_series($2::int, $3::int) n`, r.project, r.first, r.last, beforeArmsBase)
	apitest.SeedExec(t, database, r.project+"'s questions", `
		insert into asks (issue_key, author, question, created_at)
		select $1 || '-' || n, `+author+`, `+word+` || ' gauge ' || n || '?', `+at+`
		  from generate_series($2::int, $3::int) n`, r.project, r.first, r.last, beforeArmsBase)
	apitest.SeedExec(t, database, r.project+"'s messages", `
		insert into messages (issue_key, author, body, created_at)
		select $1 || '-' || n, `+author+`, `+word+` || ' note ' || n || '.', `+at+`
		  from generate_series($2::int, $3::int) n`, r.project, r.first, r.last, beforeArmsBase)
	similarity := `$5::float8 - $6::float8 * ((i.number - $3) * $4 + w)::float8 / (($7 - $3 + 1) * $4)`
	vector := apitest.PairVectorSQL("1", r.axis, similarity)
	identity := walkTwinEmbedder{}.Identity()
	apitest.SeedExec(t, database, "the vectors of "+r.project+"'s issues", `
		update embeddings e set embedded_hash = e.content_hash, model = $2, embedded_at = now(), embedding = `+vector+`
		  from issues i cross join (values (1)) as one(w)
		 where i.project_key = $1 and i.number between $3::int and $7::int and e.kind = 'issue' and e.id = i.key`,
		r.project, identity, r.first, 1, r.nearest, r.spread, r.last)
	for _, post := range []struct{ kind, owner, table string }{{"ask_part", "ask", "asks"}, {"message_block", "message", "messages"}} {
		apitest.SeedExec(t, database, "the "+post.kind+" windows of "+r.project, `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
			select '`+post.kind+`', '`+post.owner+`/' || p.id || '#b' || w, 'a window', md5(p.id::text || w), md5(p.id::text || w), $2,
			       `+vector+`, now(), array['b' || w]
			  from `+post.table+` p join issues i on i.key = p.issue_key cross join generate_series(1, $4::int) w
			 where i.project_key = $1 and i.number between $3::int and $7::int
			 order by i.number, w`,
			r.project, identity, r.first, r.windows, r.nearest, r.spread, r.last)
	}
}

func beforeArmsFilled(t *testing.T) storetest.Filled {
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
			apitest.CreateTestProject(t, handler, beforeArmsLarge, beforeArmsSmall, beforeArmsHidden)
			setTableTriggers(t, ctx, database, "embeddings", "disable", "meaning_vectors_insert", "meaning_vectors_update")
			withEmbeddingsGraphsBuiltAfter(t, ctx, database, func() {
				for _, rows := range []beforeArmsRows{
					{beforeArmsLarge, 1, 120, 10, beforeArmsArc, 0.60, 0.30},
					{beforeArmsSmall, 1, 20, 1, beforeArmsArc, 0.5907, 0.30},
					{beforeArmsHidden, 1, 40, 1, beforeArmsArc, 0.99, 0.38},
					{beforeArmsHidden, 41, 120, 1, "500 + i.number", 0.90, 0.10},
					{beforeArmsLarge, beforeArmsUnreached + 1, beforeArmsUnreached + 4, 1, "i.number - 800", 0.80, 0.02},
					{beforeArmsSmall, beforeArmsUnreached + 1, beforeArmsUnreached + 2, 1, "i.number - 700", 0.79, 0.02},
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
				        union all select issue_key, 3, 'message.created', author, to_jsonb(messages), created_at from messages
				        union all select issue_key, 4, 'comment.created', author, to_jsonb(comments), created_at from comments) p
				 order by p.seq, p.issue_key`)
			testserver.MakeProjectPrivate(t, database, deps, beforeArmsHidden)
			testserver.SeedMember(t, database, deps, walkTwinReader, "full", "")
			testserver.SeedMember(t, database, deps, beforeArmsSmallAlone, "restricted", beforeArmsSmall)
			testserver.AwaitBackgroundWrites(t, served)
			apitest.DrainThenAnalyze(t, ctx, database, "analyze")
			return nil
		},
	}
}

type beforeArmsMode struct {
	handler  http.Handler
	served   *api.ServerForTest
	tracer   *forcedWalkTracer
	fillDone bool
}

func openBeforeArms(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Reopened(t, storetest.OpenFilled(t, beforeArmsFilled(t)), func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["enable_seqscan"] = "off"
		config.ConnConfig.RuntimeParams["enable_sort"] = "off"
	})
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
	return database
}

func newBeforeArmsMode(t *testing.T, database *store.Store, off bool) *beforeArmsMode {
	t.Helper()
	apitest.SeedExec(t, database, "whether the meaning vector fill is done", `update meaning_vectors_fill set done = $1`, off)
	options := hiddenRowsServerOptions(t, database)
	mode := &beforeArmsMode{tracer: &forcedWalkTracer{}, fillDone: off}
	options.Embedder, options.Tracer = walkTwinEmbedder{}, mode.tracer
	options.MeaningVectorArms = !off
	mode.handler, _, _, mode.served = testserver.NewRegisteredTestServer(t, options)
	return mode
}

func beforeArmsEachMode(t *testing.T, hold func(t *testing.T, database *store.Store, mode *beforeArmsMode)) {
	t.Helper()
	for _, row := range []struct {
		name string
		off  bool
	}{{"the switch off", true}, {"the switch on and the fill not done", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := openBeforeArms(t)
			hold(t, database, newBeforeArmsMode(t, database, row.off))
		})
	}
}

func beforeArmsCut(t *testing.T, database *store.Store, served *api.ServerForTest) asof.Cut {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, served)
	testserver.SafeHorizon(t, served)
	cut := apitest.DatabaseCut(t, database)
	apitest.FillTextVersionsPast(t, database, cut)
	return cut
}

func (m *beforeArmsMode) send(t *testing.T, method, target string, body any, reader string) (string, []forcedWalkSent) {
	t.Helper()
	api.ServerDetachedForTest(m.served).Wait()
	m.tracer.take()
	response := apitest.WantStatus(t, method+" "+target+" as "+reader, apitest.DispatchRequest(t, m.handler, method, target, body, reader), http.StatusOK)
	api.ServerDetachedForTest(m.served).Wait()
	sent := m.tracer.take()
	pids, past := map[uint32]bool{}, strings.Contains(target, "as_of=")
	for _, statement := range sent {
		if !past && statement.sql == searchkit.MeaningArmsExportSQLForTest {
			t.Errorf("%s %s exported its snapshot", method, target)
		}
		if beforeArmsRanks(statement.sql) {
			pids[statement.pid] = true
		}
	}
	if method == http.MethodGet && len(pids) > 1 {
		t.Errorf("%s %s ranked on %d connections, want one", method, target, len(pids))
	}
	return response.Body.String(), sent
}

const beforeArmsPage = "kinds as (select * from ("

func beforeArmsRanks(statement string) bool {
	return strings.Contains(statement, beforeArmsPage) || strings.HasPrefix(statement, "/* meaning ")
}

func beforeArmsSent(t *testing.T, what string, sent []forcedWalkSent, holds string) forcedWalkSent {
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

func beforeArmsLines(results []displaymodel.SearchResult, total, reachable int, capped bool) []string {
	lines := []string{fmt.Sprintf("total=%d reachable=%d capped=%t", total, reachable, capped)}
	for _, result := range results {
		lines = append(lines, fmt.Sprintf("%s %s %.12f %s %q %s", result.Kind, result.ID, result.Rank, core.DerefForTest(result.BlockID), result.Snippet, result.Href))
	}
	return lines
}

func (m *beforeArmsMode) mark(target string) string {
	if strings.Contains(target, "as_of=") && !m.fillDone {
		return contracts.SearchDegradedEmbedderUnavailable
	}
	return ""
}

func beforeArmsAnswer(t *testing.T, target, body, mark string) (lines, items []string) {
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
	return beforeArmsLines(results, total, reachable, capped), items
}

var beforeArmsParameter = regexp.MustCompile(`\$(\d+)`)

func beforeArmsBound(statement string, arguments []any) []any {
	last := 0
	for _, found := range beforeArmsParameter.FindAllStringSubmatch(statement, -1) {
		number, _ := strconv.Atoi(found[1])
		last = max(last, number)
	}
	return arguments[:min(last, len(arguments))]
}

func beforeArmsQuery[T any](t *testing.T, database *store.Store, what, statement string, arguments []any, settings []string, read func(rows pgx.Rows) (T, error)) T {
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

func beforeArmsCounted(t *testing.T, database *store.Store, what string, sent []forcedWalkSent, arguments []any) []any {
	t.Helper()
	for _, count := range sent {
		if !strings.HasPrefix(count.sql, bm25CountSQLStart) {
			continue
		}
		last := len(arguments) - 1
		if _, number := arguments[last].(int64); !number {
			t.Fatalf("%s bound %T as its page's last argument, want the number of matches", what, arguments[last])
		}
		arguments[last] = beforeArmsQuery(t, database, what+"'s count", count.sql, forcedWalkArgs(count.args), nil, func(rows pgx.Rows) (int64, error) {
			return pgx.CollectExactlyOneRow(rows, pgx.RowTo[int64])
		})
	}
	return arguments
}

func beforeArmsRequireSame(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s answered\n  %s\nwhere main's statement answers\n  %s", what, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func beforeArmsRequireControl(t *testing.T, what string, main, exact []string, approximate bool) {
	t.Helper()
	if !approximate {
		if !slices.Equal(main, exact) {
			t.Errorf("%s: main's walks came back short and its statement answers\n  %s\nwhere an exact read of its arms answers\n  %s",
				what, strings.Join(main, "\n  "), strings.Join(exact, "\n  "))
		}
		return
	}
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

type beforeArmsForm struct {
	name, target, main, shape string
	past, approximate         bool
}

func (f beforeArmsForm) words(t *testing.T) string {
	t.Helper()
	target, err := url.Parse(f.target)
	if err != nil {
		t.Fatal(err)
	}
	return target.Query().Get("q")
}

func beforeArmsForms() []beforeArmsForm {
	query := fmt.Sprintf("q=%s&limit=%d", beforeArmsWord, apisearch.SearchMaxLimitForTest)
	v1, v2 := "/api/v1/search/results?"+query, "/api/v2/search-results?"+query
	named := fmt.Sprintf("/api/v1/search/results?q=%s+%s-7&limit=%d", beforeArmsWord, beforeArmsLarge, apisearch.SearchMaxLimitForTest)
	large, small := "&project="+beforeArmsLarge, "&project="+beforeArmsSmall
	from := "&from=" + url.QueryEscape(beforeArmsBase.Format(time.RFC3339))
	window := from + "&to=" + url.QueryEscape(beforeArmsBase.Add(110*time.Minute+30*time.Second).Format(time.RFC3339))
	since := "&updated_since=" + url.QueryEscape(beforeArmsBase.Format(time.RFC3339))
	forms := []beforeArmsForm{
		{"every project", v1, "every all", searchkit.SearchShapeMeaningEveryForTest, false, true},
		{"every project, naming an issue", named, "every all", searchkit.SearchShapeMeaningEveryForTest, false, true},
		{"one project", v1 + large, "scoped all", searchkit.SearchShapeMeaningScopedForTest, false, true},
		{"one project, naming an issue", named + large, "scoped all", searchkit.SearchShapeMeaningScopedForTest, false, true},
		{"one project whose walks come back short", v1 + small, "scoped all", searchkit.SearchShapeMeaningScopedForTest, false, false},
		{"several projects", v2 + large + small, "several all", searchkit.SearchShapeMeaningScopedForTest, false, true},
		{"every project, by one author", v1 + "&author=alice", "joined all", searchkit.SearchShapeMeaningJoinedForTest, false, true},
		{"every project, of one status", v1 + "&status=todo", "joined all", searchkit.SearchShapeMeaningJoinedForTest, false, true},
		{"every project, updated since", v1 + since, "joined all", searchkit.SearchShapeMeaningJoinedForTest, false, true},
		{"one project, by one author", v1 + "&author=alice" + large, "joined all", searchkit.SearchShapeMeaningJoinedForTest, false, true},
		{"one project whose walks come back short, by one author", v1 + "&author=alice" + small, "joined all", searchkit.SearchShapeMeaningJoinedForTest, false, false},
		{"several projects, updated since", v2 + large + small + from, "several joined all", searchkit.SearchShapeMeaningJoinedForTest, false, true},
		{"every project in a date window", v2 + window, "joined until all", searchkit.SearchShapeMeaningJoinedForTest, false, true},
		{"several projects in a date window", v2 + large + small + window, "several joined until all", searchkit.SearchShapeMeaningJoinedForTest, false, true},
		{"every project at a past time", v1, "past every all ranked", searchkit.SearchShapeMeaningAsOfForTest, true, true},
		{"one project at a past time", v1 + large, "past scoped all ranked", searchkit.SearchShapeMeaningAsOfScopedForTest, true, true},
		{"every project at a past time, by one author", v1 + "&author=alice", "past every all whole", searchkit.SearchShapeMeaningAsOfForTest, true, true},
		{"one project at a past time, by one author", v1 + "&author=alice" + large, "past scoped all whole", searchkit.SearchShapeMeaningAsOfScopedForTest, true, true},
	}
	for index, kind := range searchkit.SearchIndexedKinds {
		arm, only := searchkit.SearchMeaningUnindexedKindsForTest&(1<<index) == 0, v1+"&kind="+kind
		forms = append(forms,
			beforeArmsForm{"every project, " + kind + " alone", only, "every " + kind, searchkit.SearchShapeMeaningEveryForTest, false, arm},
			beforeArmsForm{"one project, " + kind + " alone", only + large, "scoped " + kind, searchkit.SearchShapeMeaningScopedForTest, false, arm})
		if arm {
			forms = append(forms,
				beforeArmsForm{"every project at a past time, " + kind + " alone", only, "past every " + kind + " ranked", searchkit.SearchShapeMeaningAsOfForTest, true, true},
				beforeArmsForm{"one project at a past time, " + kind + " alone", only + large, "past scoped " + kind + " ranked", searchkit.SearchShapeMeaningAsOfScopedForTest, true, true})
		}
	}
	return forms
}

func beforeArmsArmRows(t *testing.T, database *store.Store, what, statement string, arguments []any, settings []string) []string {
	t.Helper()
	head, _, _ := strings.Cut(statement, beforeArmsPage)
	bound := slices.Clone(beforeArmsBound(head, arguments))
	unread := searchkit.SearchParamsUnreadForTest(head, len(bound))
	for _, number := range unread {
		bound[number-1] = nil
	}
	arms := "select * from meaning_issue union all select * from meaning_ask union all select * from meaning_message"
	return beforeArmsQuery(t, database, what, head+searchkit.MeaningArmsUnreadSQLForTest(unread)+
		"select * from ("+arms+") a("+searchkit.MeaningArmColumnNamesForTest+") order by a.kind, a.r desc, a.id", bound, settings,
		func(rows pgx.Rows) ([]string, error) {
			return pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
				values, err := row.Values()
				return fmt.Sprint(values...), err
			})
		})
}

func requireMainsSearches(t *testing.T, past bool) {
	t.Helper()
	main := readMainMeaningStatements(t)
	beforeArmsEachMode(t, func(t *testing.T, database *store.Store, mode *beforeArmsMode) {
		var cut asof.Cut
		if past {
			cut = beforeArmsCut(t, database, mode.served)
		}
		for _, form := range beforeArmsForms() {
			if form.past != past {
				continue
			}
			t.Run(form.name, func(t *testing.T) {
				target, statement := form.target, main.statement(t, form.main)
				if past {
					target, statement = testserver.WithAsOf(t, target, cut), main.statementAt(t, form.main, cut)
				}
				body, sent := mode.send(t, http.MethodGet, target, nil, walkTwinReader)
				mark := mode.mark(target)
				got, items := beforeArmsAnswer(t, target, body, mark)
				if mark != "" {
					alone := target + "&keywords_only=true"
					words, _ := mode.send(t, http.MethodGet, alone, nil, walkTwinReader)
					if _, wordItems := beforeArmsAnswer(t, alone, words, ""); len(items) == 0 || !slices.Equal(items, wordItems) {
						t.Errorf("%s answered the items %v, want the items %v that its words alone answer", form.name, items, wordItems)
					}
					return
				}
				arguments := beforeArmsBound(statement, beforeArmsCounted(t, database, form.name, sent, forcedWalkArgs(beforeArmsSent(t, form.name, sent, beforeArmsPage).args)))
				read := func(text string, settings []string) []string {
					found := beforeArmsQuery(t, database, form.name, text, arguments, settings, func(rows pgx.Rows) (displaymodel.SearchResponse, error) {
						return searchkit.ScanSearchRowsForTest(rows, form.words(t), apisearch.SearchMaxLimitForTest, 0, false)
					})
					return beforeArmsLines(found.Results, found.Total, found.Reachable, found.TotalCapped)
				}
				walked, exact := read(statement, main.Settings), read(statement, slices.Concat(main.Settings, beforeArmsExactRead))
				copies := mainReadingCopies(t, form.main, statement)
				want := read(copies, main.Settings)
				if past {
					want = read(copies, slices.Concat(main.Settings, beforeArmsExactRead))
				}
				beforeArmsRequireSame(t, form.name, got, want)
				beforeArmsRequireControl(t, form.name, walked, exact, form.approximate)
				if shape := beforeArmsShape(t, database, body); shape != form.shape {
					t.Errorf("%s: the search's record names the shape %q, want main's %q", form.name, shape, form.shape)
				}
			})
		}
	})
}

// TestASearchBeforeTheVectorArmsRunAnswersMainsRows holds a search of the present by a server with
// DISPATCH_MEANING_VECTOR_ARMS off, and by one with it on whose meaning_vectors fill is not recorded
// done, to the statements of main at c5904af7a3be728937e9398c1401ee722404fd7e:
// testdata/search-meaning-main.json.gz is what a program built from that commit's own package
// printed (the search's forms at the present and at a past time, the related-item check's opener
// and arms, its leg to other projects and the settings their transactions open with). Each is run
// on the database the server searches, with the values the server bound, and answers are compared
// whole, rows, order, total and reachable, over every form main sends. A search ranks a document or
// a comment by the copies of its windows in meaning_vectors, so main's own-window legs are read with
// each window's distance taken from its copy (mainReadingCopies); the control reads main's
// statements as they stand.
//
// In each kind's graph of embeddings, the readable windows nearest the query are out of a walk's
// reach: each lies on an axis of its own, and every node near one keeps its links for the 80 windows
// of the hidden project nearer to it, so no node links to it. Every other readable window lies on
// one arc that a walk follows whole. So main's walk, which fills its depth from the arc, leaves the
// nearest out, and a walk of the present that comes back short of what qualifies, as the small
// project's does, gives way to an exact read, which finds them. The control reads main's arms
// exactly, with index scans off, and must answer other rows in each form whose walk leaves windows
// out. The connections have sequential scans and sorts off, since over so few rows the planner would
// read the whole table and sort it in place of a walk.
func TestASearchBeforeTheVectorArmsRunAnswersMainsRows(t *testing.T) {
	t.Parallel()
	requireMainsSearches(t, false)
}

// TestASearchAtAPastTimeBeforeTheVectorArmsRunAnswersMainsRows holds a search at a past time to
// main's statement with its arms read exactly and each text's distance taken from its copy in
// meaning_vectors, as a search at a past time ranks: such a search compares every text, so it finds
// the nearest windows that main's walk leaves out. The control, on main's statement as it stands,
// shows that the walk does leave them out.
// A search at a past time reads on a second connection whichever way the vector arms are set, so it
// alone may export its snapshot. While the meaning_vectors fill is not done, a search at a past time
// is marked embedder_unavailable and answers the items that the same search with keywords_only answers.
func TestASearchAtAPastTimeBeforeTheVectorArmsRunAnswersMainsRows(t *testing.T) {
	t.Parallel()
	requireMainsSearches(t, true)
}

// TestARelatedCheckBeforeTheVectorArmsRunAnswersMainsRows holds the related-item check and its leg
// to other projects as TestASearchBeforeTheVectorArmsRunAnswersMainsRows holds a search: the check
// by its three arms' rows, since its keyword half is this server's own, and the leg by what the
// server offers of it.
func TestARelatedCheckBeforeTheVectorArmsRunAnswersMainsRows(t *testing.T) {
	t.Parallel()
	main := readMainMeaningStatements(t)
	exactly := slices.Concat(main.Settings, beforeArmsExactRead)
	beforeArmsEachMode(t, func(t *testing.T, database *store.Store, mode *beforeArmsMode) {
		for _, project := range []struct {
			key         string
			approximate bool
		}{{beforeArmsLarge, true}, {beforeArmsSmall, false}} {
			t.Run("the check of "+project.key, func(t *testing.T) {
				_, sent := mode.send(t, http.MethodPost, "/api/v1/projects/"+project.key+"/related",
					map[string]any{"title": "Meridian ledger", "text": "Meridian ledger."}, walkTwinReader)
				check := beforeArmsSent(t, "the check", sent, "union all select * from meaning_issue")
				arguments, statement := forcedWalkArgs(check.args), main.statement(t, "related scoped")
				what := "the check of " + project.key
				got := beforeArmsArmRows(t, database, what, check.sql, arguments, main.Settings)
				want := beforeArmsArmRows(t, database, what, statement, arguments, main.Settings)
				beforeArmsRequireSame(t, what, got, want)
				beforeArmsRequireControl(t, what, want, beforeArmsArmRows(t, database, what, statement, arguments, exactly), project.approximate)
			})
			t.Run("the leg to projects other than "+project.key, func(t *testing.T) {
				caller, identity := model.BrowserActor(walkTwinReader), walkTwinEmbedder{}.Identity()
				viewer, err := access.Resolve(t.Context(), database.Pool, caller)
				if err != nil {
					t.Fatal(err)
				}
				offered, err := api.ServerRelatedOtherProjectsForTest(mode.served, core.WithRequestViewer(t.Context(), caller), apitest.QueryVector(), project.key, identity, viewer, nil)
				if err != nil {
					t.Fatal(err)
				}
				arguments := []any{embed.Literal(apitest.QueryVector()), project.key, identity, searchkit.SearchMeaningFloorForTest, contracts.SearchKindDepth,
					refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer)}
				what := "the leg to projects other than " + project.key
				read := func(settings []string) []string {
					return beforeArmsQuery(t, database, what, main.statement(t, "related other projects"), arguments, settings, beforeArmsLegRows)
				}
				got := make([]string, len(offered))
				for index, result := range offered {
					got[index] = fmt.Sprintf("%s %s %s %.12f", result.ID, result.Owner.Key, result.Owner.Project, result.Rank)
				}
				want := read(main.Settings)
				beforeArmsRequireSame(t, what, got, want)
				beforeArmsRequireControl(t, what, want, read(exactly), project.key == beforeArmsSmall)
			})
		}
	})
}

func beforeArmsLegRows(rows pgx.Rows) ([]string, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var issue, title, status, artifact, slug, name, documentSlug, documentName, block *string
		var project, id string
		var primary bool
		var rank float64
		err := row.Scan(&issue, &title, &status, &artifact, &slug, &name, &project, &documentSlug, &documentName, &primary, &id, &block, &rank)
		return fmt.Sprintf("%s %s %s %.12f", id, core.DerefForTest(issue), project, rank), err
	})
}

func beforeArmsShape(t *testing.T, database *store.Store, body string) string {
	t.Helper()
	var recorded struct {
		SearchID string `json:"search_id"`
	}
	if err := json.Unmarshal([]byte(body), &recorded); err != nil {
		t.Fatal(err)
	}
	return oneSearchRecord(t, database, "id = $1::uuid", recorded.SearchID).Shape
}

// TestASearchBeforeTheVectorArmsRunNamesNoHiddenRow holds what the arms on their old graphs still
// owe a reader. Windows of the hidden project are nearer the query than every readable one and lie
// in the same graphs, so a walk passes over them, and which readable items it finds can depend on
// them; none of them is returned, offered or counted.
//
// The reader of the small project alone is answered items of it and no other, every one of them at
// the present, with a total of that many; the control is the owner of the hidden project, whom the
// same requests answer more than those, a hidden item among them.
func TestASearchBeforeTheVectorArmsRunNamesNoHiddenRow(t *testing.T) {
	t.Parallel()
	itemsOf := func(t *testing.T, database *store.Store, project string) map[string][]string {
		t.Helper()
		items := map[string][]string{}
		rows, err := database.Pool.Query(t.Context(), `
			select 'issue', key from issues where project_key = $1
			union all select 'ask', k.id::text from asks k join issues i on i.key = k.issue_key where i.project_key = $1
			union all select 'message', m.id::text from messages m join issues i on i.key = m.issue_key where i.project_key = $1`, project)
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
	beforeArmsEachMode(t, func(t *testing.T, database *store.Store, mode *beforeArmsMode) {
		small, hidden := itemsOf(t, database, beforeArmsSmall), itemsOf(t, database, beforeArmsHidden)
		among := func(items, of []string) bool {
			return slices.ContainsFunc(items, func(item string) bool { return slices.Contains(of, item) })
		}
		cut := beforeArmsCut(t, database, mode.served)
		for _, kind := range []string{"issue", "ask", "message"} {
			present := fmt.Sprintf("/api/v1/search/results?q=%s&kind=%s&limit=%d", beforeArmsWord, kind, apisearch.SearchMaxLimitForTest)
			for _, search := range []struct {
				name, target string
				whole        bool
			}{{kind, present, true}, {kind + " at a past time", testserver.WithAsOf(t, present, cut), false}} {
				t.Run(search.name, func(t *testing.T) {
					read := func(reader string) (string, []string) {
						body, _ := mode.send(t, http.MethodGet, search.target, nil, reader)
						lines, items := beforeArmsAnswer(t, search.target, body, mode.mark(search.target))
						return lines[0], items
					}
					counted, items := read(beforeArmsSmallAlone)
					want := fmt.Sprintf("total=%[1]d reachable=%[1]d capped=false", len(items))
					if counted != want || len(items) == 0 || slices.ContainsFunc(items, func(item string) bool { return !slices.Contains(small[kind], item) }) {
						t.Errorf("the reader of %s alone was answered %s and %v; want %s and no %s but its own", beforeArmsSmall, counted, items, want, kind)
					}
					if search.whole && len(items) != len(small[kind]) {
						t.Errorf("the reader of %s alone was answered %d of its %d %ss: %v", beforeArmsSmall, len(items), len(small[kind]), kind, items)
					}
					if _, items := read(walkTwinReader); among(items, hidden[kind]) {
						t.Errorf("the reader of %s and %s was answered a %s of %s: %v", beforeArmsLarge, beforeArmsSmall, kind, beforeArmsHidden, items)
					}
					if owned, items := read("alice"); owned == want || !among(items, hidden[kind]) {
						t.Errorf("control: the owner of %s was answered %s and %v, want more, with a %s of it", beforeArmsHidden, owned, items, kind)
					}
				})
			}
		}
		t.Run("the check of "+beforeArmsSmall, func(t *testing.T) {
			offered := func(reader string) []string {
				body, _ := mode.send(t, http.MethodPost, "/api/v1/projects/"+beforeArmsSmall+"/related",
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
			every := slices.Concat(hidden["issue"], hidden["ask"], hidden["message"])
			for _, reader := range []string{beforeArmsSmallAlone, walkTwinReader} {
				if items := offered(reader); among(items, every) {
					t.Errorf("the check offers %s, who may not read %s, an item of it: %v", reader, beforeArmsHidden, items)
				}
			}
			if items := offered("alice"); !among(items, every) {
				t.Errorf("control: the check offers the owner of %s %v, want an item of it", beforeArmsHidden, items)
			}
		})
	})
}

//nolint:paralleltest // the document writer's staged schema setting is process-wide.
func TestASearchByMeaningKeepsANowPrivatePlanBinding(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	for _, row := range []struct {
		name string
		arms bool
	}{{"the switch off", false}, {"the switch on", true}} {
		t.Run(row.name, func(t *testing.T) { requireNowPrivatePlanBindingKept(t, row.arms) })
	}
}

func requireNowPrivatePlanBindingKept(t *testing.T, arms bool) {
	t.Helper()
	const query, unshared, meant = "orrery", "planetarium", "Lantern keeping"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		query: apitest.QueryVector(), unshared: apitest.QueryVector(), apitest.IssueEmbeddingText(meant, ""): apitest.AngledVector(0.9, 2),
	}}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour, Embedder: embedder, MeaningVectorArms: arms})
	rig.Database.TextVersionsReachMargin = apitest.AsOfReachMargin
	producer := rig.Issue(t, apitest.PrivateTestProject, "First producer", nil)
	public := rig.Issue(t, apitest.BrokerTestProject, "Second producer", nil)
	consumer := rig.Issue(t, apitest.BrokerTestProject, "Assembly plan", nil)
	byMeaning := rig.Issue(t, apitest.BrokerTestProject, meant, nil)
	testserver.CreateIssueDocument(t, rig.Handler, producer, "plan.md",
		":::plan_task{#hidden-input role=\"implementer\"}\nPrepare the first input.\n:::\n")
	testserver.CreateIssueDocument(t, rig.Handler, public, "plan.md",
		":::plan_task{#public-input role=\"implementer\"}\nPrepare the second input.\n:::\n")
	privateRef := "dispatch://" + producer + "/artifact/plan-md#b-hidden-input"
	publicRef := "dispatch://" + public + "/artifact/plan-md#b-public-input"
	const prose = "ledger before assembly."
	plan := testserver.CreateIssueDocument(t, rig.Handler, consumer, "plan.md",
		":::plan_task{#assemble role=\"implementer\" needs=\""+privateRef+" "+publicRef+"\"}\nRecord the orrery "+prose+"\n:::\n")
	testserver.SettleServed(t, rig.Served)
	testserver.WindowOwedOwners(t, rig.Deps)
	apitest.EmbedWindowsAs(t, rig.Database, embedder, "document_block", plan.ID, apitest.AngledVector(0.95, 3))
	apitest.ProcessAllPending(t, rig.Database, embedder)
	testserver.RefreshTermStats(t, rig.Database, apitest.BrokerTestProject)
	if arms {
		graphs(t, rig.Database)
	}
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.FillTextVersionsPast(t, rig.Database, cut)

	get := func(t *testing.T, token, path string) *httptest.ResponseRecorder {
		t.Helper()
		request := rig.Caller.Presenting(t, http.MethodGet, path, token, nil)
		request.Header.Set("Dispatch-Trees", "1")
		response := rig.Serve(request)
		apitest.RequireTaken(t, "read "+path, response, http.StatusOK)
		return response
	}
	check := func(t *testing.T, token string) {
		t.Helper()
		requireSnippet := func(name, snippet, tree string) {
			t.Helper()
			for part, text := range map[string]string{"snippet": snippet, "snippet tree": tree} {
				for _, typed := range []string{prose, publicRef, privateRef} {
					if !strings.Contains(text, typed) {
						t.Errorf("%s: the %s lost %q, which the plan's author typed: %s", name, part, typed, text)
					}
				}
			}
		}
		searched := func(path string) (*httptest.ResponseRecorder, displaymodel.SearchResponse) {
			t.Helper()
			response := get(t, token, path)
			found := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
			api.ServerDetachedForTest(rig.Served).Wait()
			requireVectorArms(t, path, oneSearchRecord(t, rig.Database, "id = $1::uuid", found.SearchID).Shape, arms)
			return response, found
		}
		const results = "/api/v1/search/results?q="
		response, found := searched(results + query)
		hit := apitest.SearchResultOf(found, "document", plan.ID)
		if hit == nil || apitest.SearchResultOf(found, "issue", byMeaning) == nil || found.Degraded != "" {
			t.Fatalf("the search answered no plan %s beside the issue %s found by meaning: %s", plan.ID, byMeaning, response.Body)
		}
		requireSnippet("the search", hit.Snippet, string(hit.SnippetTree))

		response, found = searched(testserver.WithAsOf(t, results+query, cut))
		hit = apitest.SearchResultOf(found, "document", plan.ID)
		if hit == nil || apitest.SearchResultOf(found, "issue", byMeaning) == nil || found.Degraded != "" {
			t.Fatalf("the search at the cut answered no plan %s beside the issue %s found by meaning: %s", plan.ID, byMeaning, response.Body)
		}
		requireSnippet("the search at the cut", hit.Snippet, string(hit.SnippetTree))

		response, found = searched(results + unshared)
		hit = apitest.SearchResultOf(found, "document", plan.ID)
		if (hit != nil) != arms || found.Degraded != "" {
			t.Fatalf("the search that shares no word with the plan %s finds it: %t, want %t: %s", plan.ID, hit != nil, arms, response.Body)
		}
		if hit != nil {
			requireSnippet("the search by meaning alone", hit.Snippet, string(hit.SnippetTree))
		}

		request := rig.Caller.Presenting(t, http.MethodPost, "/api/v2/projects/"+apitest.BrokerTestProject+"/related-searches", token, map[string]any{"title": query})
		request.Header.Set("Dispatch-Trees", "1")
		response = rig.Serve(request)
		apitest.RequireTaken(t, "the related check", response, http.StatusOK)
		related := apitest.DecodeBody[displaymodel.Suggestions](t, response)
		at := slices.IndexFunc(related.Related, func(item displaymodel.WriteSuggestion) bool {
			return item.Kind == "document" && item.ID == plan.ID
		})
		if at < 0 || related.Search != searchkit.RelatedMeaningAndKeywords {
			t.Fatalf("the related check did not find the plan %s with its meaning stage: %s", plan.ID, response.Body)
		}
		requireSnippet("the related check", related.Related[at].Snippet, string(related.Related[at].SnippetTree))
	}
	t.Run("before-privacy-change", func(t *testing.T) { check(t, apitest.ScopedToken) })
	rig.MakePrivate(t)
	testserver.SettleServed(t, rig.Served)
	t.Run("authorized-after-privacy-change", func(t *testing.T) { check(t, apitest.NamingToken) })
	t.Run("outsider-after-privacy-change", func(t *testing.T) { check(t, apitest.ScopedToken) })
}
