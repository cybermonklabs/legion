//go:build testhooks

package search_test

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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

const (
	beforeArmsWord       = "meridian"
	beforeArmsLarge      = "HARB"
	beforeArmsSmall      = "QUAY"
	beforeArmsHidden     = "VALT"
	beforeArmsArc        = "2"
	beforeArmsUnreached  = 900
	beforeArmsSmallAlone = "carol@example.com"
	beforeArmsReader     = "bob"
	beforeArmsColumns    = "kind, list, issue_key, owner_artifact_id, artifact_id, id, block_id, window_id, covers, issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at, own, r"
)

var (
	beforeArmsBase      = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	beforeArmsExactRead = []string{"set local enable_indexscan = off", "set local enable_seqscan = on", "set local enable_sort = on"}
)

type beforeArmsEmbedder struct{}

func (beforeArmsEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for index := range texts {
		out[index] = apitest.QueryVector()
	}
	return out, nil
}

func (beforeArmsEmbedder) Identity() string     { return embed.BedrockModel }
func (beforeArmsEmbedder) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

type beforeArmsTracer struct {
	mu    sync.Mutex
	sent  []beforeArmsSentRow
	taken int
}

type beforeArmsSentRow struct {
	pid   uint32
	sql   string
	args  []any
	state string
	ended time.Time
}

type beforeArmsTraceKey struct{}

func (r *beforeArmsTracer) add(sent beforeArmsSentRow) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, sent)
	return r.taken + len(r.sent) - 1
}

func (r *beforeArmsTracer) end(at int, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	at -= r.taken
	if at < 0 {
		return
	}
	r.sent[at].ended = time.Now()
	if err != nil {
		r.sent[at].state = "error"
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			r.sent[at].state = pgErr.Code
		}
	}
}

func (r *beforeArmsTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, beforeArmsTraceKey{}, r.add(beforeArmsSentRow{pid: conn.PgConn().PID(), sql: data.SQL, args: slices.Clone(data.Args)}))
}

func (r *beforeArmsTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if at, ok := ctx.Value(beforeArmsTraceKey{}).(int); ok {
		r.end(at, data.Err)
	}
}

func (r *beforeArmsTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (r *beforeArmsTracer) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	r.end(r.add(beforeArmsSentRow{pid: conn.PgConn().PID(), sql: data.SQL, args: slices.Clone(data.Args)}), data.Err)
}

func (r *beforeArmsTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (r *beforeArmsTracer) take() []beforeArmsSentRow {
	r.mu.Lock()
	defer r.mu.Unlock()
	sent := r.sent
	r.sent, r.taken = nil, r.taken+len(sent)
	return sent
}

func beforeArmsArgs(arguments []any) []any {
	return slices.DeleteFunc(slices.Clone(arguments), func(argument any) bool {
		_, mode := argument.(pgx.QueryExecMode)
		return mode
	})
}

func beforeArmsUnreadParams(text string, last int) []int {
	named := make([]bool, last+1)
	for at := 0; at < len(text); at++ {
		if text[at] != '$' {
			continue
		}
		end, number := at+1, 0
		for end < len(text) && '0' <= text[end] && text[end] <= '9' {
			number = number*10 + int(text[end]-'0')
			end++
		}
		if end > at+1 && number <= last {
			named[number] = true
		}
		at = end - 1
	}
	var unread []int
	for number := 1; number <= last; number++ {
		if !named[number] {
			unread = append(unread, number)
		}
	}
	return unread
}

func beforeArmsUnreadSQL(unread []int) string {
	names := []string{"true"}
	for _, number := range unread {
		names = append(names, core.SearchParamForTest(number)+"::text")
	}
	return "meaning_arms_unread as (select " + strings.Join(names, ", ") + ")\n"
}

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
	identity := beforeArmsEmbedder{}.Identity()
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
			options.Embedder, options.SearchItemsWorkerRuns = beforeArmsEmbedder{}, false
			handler, deps, served, stop := testserver.NewStoppableTestServer(t, options)
			defer func() {
				stop()
				(*api.ServerReadWorkersForTest(served)).Wait()
			}()
			apitest.CreateTestProject(t, handler, beforeArmsLarge, beforeArmsSmall, beforeArmsHidden)
			setEmbeddingsTriggers(t, ctx, database, "disable", "meaning_vectors_insert", "meaning_vectors_update")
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
			setEmbeddingsTriggers(t, ctx, database, "enable", "meaning_vectors_insert", "meaning_vectors_update")
			apitest.SeedExec(t, database, "each question answered", `update asks set kind = 'question', state = 'answered', answer = '{"text":"Settled."}'`)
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
				          union all select 'document_block', id::text || '#b1' from artifacts where slug like 'chart-%') o) w`, beforeArmsEmbedder{}.Identity())
			apitest.SeedExec(t, database, "each item's event, from which the fill makes its text at a past time", `
				insert into events (issue_key, seq, type, actor, payload, notify, created_at)
				select p.issue_key, p.seq, p.type, p.author, p.payload - 'search', false, p.created_at
				  from (select key as issue_key, 1 as seq, 'issue.created' as type, created_by as author, to_jsonb(issues) as payload, created_at from issues
				        union all select issue_key, 2, 'ask.opened', author, to_jsonb(asks), created_at from asks
				        union all select issue_key, 3, 'message.created', author, to_jsonb(messages), created_at from messages
				        union all select issue_key, 4, 'comment.created', author, to_jsonb(comments), created_at from comments) p
				 order by p.seq, p.issue_key`)
			testserver.MakeProjectPrivate(t, database, deps, beforeArmsHidden)
			testserver.SeedMember(t, database, deps, beforeArmsReader, "full", "")
			testserver.SeedMember(t, database, deps, beforeArmsSmallAlone, "restricted", beforeArmsSmall)
			testserver.AwaitBackgroundWrites(t, served)
			apitest.DrainThenAnalyze(t, ctx, database, "analyze")
			return nil
		},
	}
}

type beforeArmsMode struct {
	handler http.Handler
	served  *api.ServerForTest
	tracer  *beforeArmsTracer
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

func newBeforeArmsMode(t *testing.T, database *store.Store) *beforeArmsMode {
	t.Helper()
	options := hiddenRowsServerOptions(t, database)
	mode := &beforeArmsMode{tracer: &beforeArmsTracer{}}
	options.Embedder, options.Tracer = beforeArmsEmbedder{}, mode.tracer
	mode.handler, _, _, mode.served = testserver.NewRegisteredTestServer(t, options)
	return mode
}

func beforeArmsCut(t *testing.T, database *store.Store, served *api.ServerForTest) asof.Cut {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, served)
	testserver.SafeHorizon(t, served)
	cut := apitest.DatabaseCut(t, database)
	apitest.FillTextVersionsPast(t, database, cut)
	return cut
}

func (m *beforeArmsMode) send(t *testing.T, method, target string, body any, reader string) (string, []beforeArmsSentRow) {
	t.Helper()
	api.ServerDetachedForTest(m.served).Wait()
	m.tracer.take()
	response := apitest.WantStatus(t, method+" "+target+" as "+reader, apitest.DispatchRequest(t, m.handler, method, target, body, reader), http.StatusOK)
	api.ServerDetachedForTest(m.served).Wait()
	sent := m.tracer.take()
	pids := map[uint32]bool{}
	for _, statement := range sent {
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
	return strings.Contains(statement, beforeArmsPage)
}

func beforeArmsSent(t *testing.T, what string, sent []beforeArmsSentRow, holds string) beforeArmsSentRow {
	t.Helper()
	var found []beforeArmsSentRow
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

func beforeArmsAnswer(t *testing.T, target, body string) (lines, items []string) {
	t.Helper()
	var results []displaymodel.SearchResult
	var total, reachable int
	var capped bool
	var degraded string
	if strings.HasPrefix(target, "/api/v2/") {
		var page api.SearchResultsV2ForTest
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
	if degraded != "" {
		t.Errorf("%s answered degraded %q, want its meaning half whole", target, degraded)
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
	tx, err := database.Pool.BeginTx(ctx, core.PresentSearchTxForTest)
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

func (f beforeArmsForm) readsAuthorsPosts() bool {
	return !f.past && f.approximate && strings.Contains(f.target, "&author=")
}

func beforeArmsPostsExact(t *testing.T, statement string) string {
	t.Helper()
	for _, kind := range []string{"ask", "message"} {
		walk := fmt.Sprintf("limit %d\n),\nmeaning_%s_walk_full as", core.SearchWindowCandidatesForTest, kind)
		if strings.Count(statement, walk) != 1 {
			t.Fatalf("main's statement ends the walk of its %s arm %d times as %q, want once", kind, strings.Count(statement, walk), walk)
		}
		statement = strings.Replace(statement, walk, fmt.Sprintf("limit 0\n),\nmeaning_%s_walk_full as", kind), 1)
	}
	return statement
}

func beforeArmsForms() []beforeArmsForm {
	query := fmt.Sprintf("q=%s&limit=%d", beforeArmsWord, api.SearchMaxLimitForTest)
	v1, v2 := "/api/v1/search/results?"+query, "/api/v2/search-results?"+query
	named := fmt.Sprintf("/api/v1/search/results?q=%s+%s-7&limit=%d", beforeArmsWord, beforeArmsLarge, api.SearchMaxLimitForTest)
	large, small := "&project="+beforeArmsLarge, "&project="+beforeArmsSmall
	from := "&from=" + url.QueryEscape(beforeArmsBase.Format(time.RFC3339))
	window := from + "&to=" + url.QueryEscape(beforeArmsBase.Add(110*time.Minute+30*time.Second).Format(time.RFC3339))
	since := "&updated_since=" + url.QueryEscape(beforeArmsBase.Format(time.RFC3339))
	forms := []beforeArmsForm{
		{"every project", v1, "every all", core.SearchShapeMeaningEveryForTest, false, true},
		{"every project, naming an issue", named, "every all", core.SearchShapeMeaningEveryForTest, false, true},
		{"one project", v1 + large, "scoped all", core.SearchShapeMeaningScopedForTest, false, true},
		{"one project, naming an issue", named + large, "scoped all", core.SearchShapeMeaningScopedForTest, false, true},
		{"one project whose walks come back short", v1 + small, "scoped all", core.SearchShapeMeaningScopedForTest, false, false},
		{"several projects", v2 + large + small, "several all", core.SearchShapeMeaningScopedForTest, false, true},
		{"every project, by one author", v1 + "&author=alice", "joined all", core.SearchShapeMeaningJoinedForTest, false, true},
		{"every project, of one status", v1 + "&status=todo", "joined all", core.SearchShapeMeaningJoinedForTest, false, true},
		{"every project, updated since", v1 + since, "joined all", core.SearchShapeMeaningJoinedForTest, false, true},
		{"one project, by one author", v1 + "&author=alice" + large, "joined all", core.SearchShapeMeaningJoinedForTest, false, true},
		{"one project whose walks come back short, by one author", v1 + "&author=alice" + small, "joined all", core.SearchShapeMeaningJoinedForTest, false, false},
		{"several projects, updated since", v2 + large + small + from, "several joined all", core.SearchShapeMeaningJoinedForTest, false, true},
		{"every project in a date window", v2 + window, "joined until all", core.SearchShapeMeaningJoinedForTest, false, true},
		{"several projects in a date window", v2 + large + small + window, "several joined until all", core.SearchShapeMeaningJoinedForTest, false, true},
		{"every project at a past time", v1, "past every all ranked", core.SearchShapeMeaningAsOfForTest, true, true},
		{"one project at a past time", v1 + large, "past scoped all ranked", core.SearchShapeMeaningAsOfScopedForTest, true, true},
		{"every project at a past time, by one author", v1 + "&author=alice", "past every all whole", core.SearchShapeMeaningAsOfForTest, true, true},
		{"one project at a past time, by one author", v1 + "&author=alice" + large, "past scoped all whole", core.SearchShapeMeaningAsOfScopedForTest, true, true},
	}
	for index, kind := range core.SearchIndexedKindsForTest {
		arm, only := core.SearchMeaningUnindexedKindsForTest&(1<<index) == 0, v1+"&kind="+kind
		forms = append(forms,
			beforeArmsForm{"every project, " + kind + " alone", only, "every " + kind, core.SearchShapeMeaningEveryForTest, false, arm},
			beforeArmsForm{"one project, " + kind + " alone", only + large, "scoped " + kind, core.SearchShapeMeaningScopedForTest, false, arm})
		if arm {
			forms = append(forms,
				beforeArmsForm{"every project at a past time, " + kind + " alone", only, "past every " + kind + " ranked", core.SearchShapeMeaningAsOfForTest, true, true},
				beforeArmsForm{"one project at a past time, " + kind + " alone", only + large, "past scoped " + kind + " ranked", core.SearchShapeMeaningAsOfScopedForTest, true, true})
		}
	}
	return forms
}

func beforeArmsArmRows(t *testing.T, database *store.Store, what, statement string, arguments []any, settings []string) []string {
	t.Helper()
	head, _, _ := strings.Cut(statement, beforeArmsPage)
	bound := slices.Clone(beforeArmsBound(head, arguments))
	unread := beforeArmsUnreadParams(head, len(bound))
	for _, number := range unread {
		bound[number-1] = nil
	}
	arms := "select * from meaning_issue union all select * from meaning_ask union all select * from meaning_message"
	return beforeArmsQuery(t, database, what, head+beforeArmsUnreadSQL(unread)+
		"select * from ("+arms+") a("+beforeArmsColumns+") order by a.kind, a.r desc, a.id", bound, settings,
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
	database := openBeforeArms(t)
	mode := newBeforeArmsMode(t, database)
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
			body, sent := mode.send(t, http.MethodGet, target, nil, beforeArmsReader)
			got, _ := beforeArmsAnswer(t, target, body)
			arguments := beforeArmsBound(statement, beforeArmsArgs(beforeArmsSent(t, form.name, sent, beforeArmsPage).args))
			read := func(statement string, settings []string) []string {
				found := beforeArmsQuery(t, database, form.name, statement, arguments, settings, func(rows pgx.Rows) (displaymodel.SearchResponse, error) {
					return core.ScanSearchRowsForTest(rows, form.words(t), api.SearchMaxLimitForTest, 0, false)
				})
				return beforeArmsLines(found.Results, found.Total, found.Reachable, found.TotalCapped)
			}
			want, control := read(statement, main.Settings), read(statement, slices.Concat(main.Settings, beforeArmsExactRead))
			if form.readsAuthorsPosts() {
				want, control = read(beforeArmsPostsExact(t, statement), main.Settings), want
			}
			beforeArmsRequireSame(t, form.name, got, want)
			beforeArmsRequireControl(t, form.name, want, control, form.approximate)
			if shape := beforeArmsShape(t, database, body); shape != form.shape {
				t.Errorf("%s: the search's record names the shape %q, want main's %q", form.name, shape, form.shape)
			}
		})
	}
}

// TestASearchBeforeTheVectorArmsRunAnswersMainsRows holds the meaning half of a search of the
// present to the statements of main at c5904af7a3be728937e9398c1401ee722404fd7e:
// testdata/search-meaning-main.json.gz is what a program built from that commit's own package
// printed (the search's forms at the present and at a past time, the related-item check's opener
// and arms, its leg to other projects and the settings their transactions open with). Each is run
// on the database the server searches, with the values the server bound, and answers are compared
// whole, rows, order, total and reachable, over every form main sends.
//
// In each kind's graph of embeddings, the readable windows nearest the query are out of a walk's
// reach: each lies on an axis of its own, and every node near one keeps its links for the 80 windows
// of the hidden project nearer to it, so no node links to it. Every other readable window lies on
// one arc that a walk follows whole. So main's walk, which fills its depth from the arc, leaves the
// nearest out, and a walk of the present that comes back short of what qualifies, as the small
// project's does, gives way to an exact read, which finds them. The control reads main's arms
// exactly, with index scans off, and must answer other rows in each form whose walk leaves windows
// out. A search by one author reads that author's asks and messages exactly, so it is held to main's
// statement with the walks of those two arms left empty (beforeArmsPostsExact), which main then reads
// exactly, and its control is main's statement as it stands. The connections have sequential scans
// and sorts off, since over so few rows the planner would read the whole table and sort it in place
// of a walk.
func TestASearchBeforeTheVectorArmsRunAnswersMainsRows(t *testing.T) {
	t.Parallel()
	requireMainsSearches(t, false)
}

// TestASearchAtAPastTimeBeforeTheVectorArmsRunAnswersMainsRows holds what
// TestASearchBeforeTheVectorArmsRunAnswersMainsRows does, for a search at a past time, whose arms
// keep the rows their walk found however few.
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
	database := openBeforeArms(t)
	mode := newBeforeArmsMode(t, database)
	for _, project := range []struct {
		key         string
		approximate bool
	}{{beforeArmsLarge, true}, {beforeArmsSmall, false}} {
		t.Run("the check of "+project.key, func(t *testing.T) {
			_, sent := mode.send(t, http.MethodPost, "/api/v1/projects/"+project.key+"/related",
				map[string]any{"title": "Meridian ledger", "text": "Meridian ledger."}, beforeArmsReader)
			check := beforeArmsSent(t, "the check", sent, "union all select * from meaning_issue")
			arguments, statement := beforeArmsArgs(check.args), main.statement(t, "related scoped")
			what := "the check of " + project.key
			got := beforeArmsArmRows(t, database, what, check.sql, arguments, main.Settings)
			want := beforeArmsArmRows(t, database, what, statement, arguments, main.Settings)
			beforeArmsRequireSame(t, what, got, want)
			beforeArmsRequireControl(t, what, want, beforeArmsArmRows(t, database, what, statement, arguments, exactly), project.approximate)
		})
		t.Run("the leg to projects other than "+project.key, func(t *testing.T) {
			caller, identity := model.BrowserActor(beforeArmsReader), beforeArmsEmbedder{}.Identity()
			viewer, err := access.Resolve(t.Context(), database.Pool, caller)
			if err != nil {
				t.Fatal(err)
			}
			offered, err := api.ServerRelatedOtherProjectsForTest(mode.served, core.WithRequestViewerForTest(t.Context(), caller), apitest.QueryVector(), project.key, identity, viewer, nil)
			if err != nil {
				t.Fatal(err)
			}
			arguments := []any{embed.Literal(apitest.QueryVector()), project.key, identity, core.SearchMeaningFloorForTest, contracts.SearchKindDepth,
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

// TestASearchBeforeTheVectorArmsRunNamesNoHiddenRow holds what a search by meaning
// owes a reader. Windows of the hidden project are nearer the query than every readable one and lie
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
	database := openBeforeArms(t)
	mode := newBeforeArmsMode(t, database)
	small, hidden := itemsOf(t, database, beforeArmsSmall), itemsOf(t, database, beforeArmsHidden)
	among := func(items, of []string) bool {
		return slices.ContainsFunc(items, func(item string) bool { return slices.Contains(of, item) })
	}
	cut := beforeArmsCut(t, database, mode.served)
	for _, kind := range []string{"issue", "ask", "message"} {
		present := fmt.Sprintf("/api/v1/search/results?q=%s&kind=%s&limit=%d", beforeArmsWord, kind, api.SearchMaxLimitForTest)
		for _, search := range []struct {
			name, target string
			whole        bool
		}{{kind, present, true}, {kind + " at a past time", testserver.WithAsOf(t, present, cut), false}} {
			t.Run(search.name, func(t *testing.T) {
				read := func(reader string) (string, []string) {
					body, _ := mode.send(t, http.MethodGet, search.target, nil, reader)
					lines, items := beforeArmsAnswer(t, search.target, body)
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
				if _, items := read(beforeArmsReader); among(items, hidden[kind]) {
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
			if len(made.Related) == 0 || made.Search != core.RelatedMeaningAndKeywordsForTest {
				t.Errorf("the check as %s offers %v, searched by %s; want related items by meaning and keywords", reader, items, made.Search)
			}
			return items
		}
		every := slices.Concat(hidden["issue"], hidden["ask"], hidden["message"])
		for _, reader := range []string{beforeArmsSmallAlone, beforeArmsReader} {
			if items := offered(reader); among(items, every) {
				t.Errorf("the check offers %s, who may not read %s, an item of it: %v", reader, beforeArmsHidden, items)
			}
		}
		if items := offered("alice"); !among(items, every) {
			t.Errorf("control: the check offers the owner of %s %v, want an item of it", beforeArmsHidden, items)
		}
	})
}

// A search that runs its meaning statement draws a plan's snippet from the text that its reader may
// read, as a search by keywords alone does (TestCurrentBlockAndPastSearchConcealANowPrivatePlanBinding),
// and so does a related check whose meaning stage answered: a need of an issue in a project made
// private is gone from the snippet and its tree for a reader outside that project, and stays for a
// reader inside. Control: the same answer holds an issue that shares no word with the query, so the
// meaning statement drew the page.
//
//nolint:paralleltest // the document writer's staged schema setting is process-wide.
func TestASearchByMeaningConcealsANowPrivatePlanBinding(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	const query, meant = "orrery", "Lantern keeping"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		query: apitest.QueryVector(), apitest.IssueEmbeddingText(meant, ""): apitest.AngledVector(0.9, 2),
	}}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour, SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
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
	apitest.ProcessAllPending(t, rig.Database, embedder)
	testserver.RefreshTermStats(t, rig.Database, apitest.BrokerTestProject)

	get := func(t *testing.T, token, path string) *httptest.ResponseRecorder {
		t.Helper()
		request := rig.Caller.Presenting(t, http.MethodGet, path, token, nil)
		request.Header.Set("Dispatch-Trees", "1")
		response := rig.Serve(request)
		apitest.RequireTaken(t, "read "+path, response, http.StatusOK)
		return response
	}
	check := func(t *testing.T, token string, seesPrivate bool) {
		t.Helper()
		requireSnippet := func(name, snippet, tree string) {
			t.Helper()
			for part, text := range map[string]string{"snippet": snippet, "snippet tree": tree} {
				if !strings.Contains(text, prose) || !strings.Contains(text, publicRef) {
					t.Errorf("%s: the %s lost the plan's prose or its visible need %q: %s", name, part, publicRef, text)
				}
				if seesPrivate && !strings.Contains(text, privateRef) {
					t.Errorf("%s: the %s lost the need %q that its reader may read: %s", name, part, privateRef, text)
				}
				if !seesPrivate && (strings.Contains(text, producer) || strings.Contains(text, "hidden-input")) {
					t.Errorf("%s: the %s names the need of a now private issue, %q: %s", name, part, privateRef, text)
				}
			}
		}
		response := get(t, token, "/api/v1/search/results?q="+query)
		found := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		hit := apitest.SearchResultOf(found, "document", plan.ID)
		if hit == nil || apitest.SearchResultOf(found, "issue", byMeaning) == nil || found.Degraded != "" {
			t.Fatalf("the search answered no plan %s beside the issue %s found by meaning: %s", plan.ID, byMeaning, response.Body)
		}
		requireSnippet("the search", hit.Snippet, string(hit.SnippetTree))

		response = get(t, token, "/api/v1/projects/"+apitest.BrokerTestProject+"/related?title="+query)
		related := apitest.DecodeBody[displaymodel.Suggestions](t, response)
		at := slices.IndexFunc(related.Related, func(item displaymodel.WriteSuggestion) bool {
			return item.Kind == "document" && item.ID == plan.ID
		})
		if at < 0 || related.Search != core.RelatedMeaningAndKeywordsForTest {
			t.Fatalf("the related check did not find the plan %s with its meaning stage: %s", plan.ID, response.Body)
		}
		requireSnippet("the related check", related.Related[at].Snippet, string(related.Related[at].SnippetTree))
	}
	t.Run("before-privacy-change", func(t *testing.T) { check(t, apitest.ScopedToken, true) })
	rig.MakePrivate(t)
	testserver.SettleServed(t, rig.Served)
	t.Run("authorized-after-privacy-change", func(t *testing.T) { check(t, apitest.NamingToken, true) })
	t.Run("outsider-after-privacy-change", func(t *testing.T) { check(t, apitest.ScopedToken, false) })
}
