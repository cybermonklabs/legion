//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	beforeArmsWord       = "meridian"
	beforeArmsLarge      = "HARB"
	beforeArmsSmall      = "QUAY"
	beforeArmsHidden     = "VALT"
	beforeArmsArc        = "2"
	beforeArmsUnreached  = 900
	beforeArmsSmallAlone = "carol@example.com"
	beforeArmsReader     = "bob"
)

var beforeArmsBase = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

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
	sent    *apitest.BackendStatements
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
	mode := &beforeArmsMode{sent: &apitest.BackendStatements{}}
	options.Embedder, options.Tracer = beforeArmsEmbedder{}, mode.sent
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

func (m *beforeArmsMode) send(t *testing.T, method, target string, body any, reader string) string {
	t.Helper()
	api.ServerDetachedForTest(m.served).Wait()
	before := len(m.sent.Statements())
	response := apitest.WantStatus(t, method+" "+target+" as "+reader, apitest.DispatchRequest(t, m.handler, method, target, body, reader), http.StatusOK)
	api.ServerDetachedForTest(m.served).Wait()
	pids := map[uint32]bool{}
	for _, statement := range m.sent.Statements()[before:] {
		if strings.Contains(statement.Sql, "kinds as (select * from (") {
			pids[statement.Pid] = true
		}
	}
	if method == http.MethodGet && len(pids) > 1 {
		t.Errorf("%s %s ranked on %d connections, want one", method, target, len(pids))
	}
	return response.Body.String()
}

func beforeArmsAnswer(t *testing.T, target, body string) (counted string, items []string) {
	t.Helper()
	var found displaymodel.SearchResponse
	if err := json.Unmarshal([]byte(body), &found); err != nil {
		t.Fatalf("decode the answer of %s: %v", target, err)
	}
	if found.Degraded != "" {
		t.Errorf("%s answered degraded %q, want its meaning half whole", target, found.Degraded)
	}
	for _, result := range found.Results {
		items = append(items, result.Kind+" "+result.ID)
	}
	return fmt.Sprintf("total=%d reachable=%d capped=%t", found.Total, found.Reachable, found.TotalCapped), items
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
					return beforeArmsAnswer(t, search.target, mode.send(t, http.MethodGet, search.target, nil, reader))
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
			body := mode.send(t, http.MethodPost, "/api/v1/projects/"+beforeArmsSmall+"/related",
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
