//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rerank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	pageTwoFull       = "page.full@example.com"
	pageTwoRestricted = "page.restricted@example.com"
	pageTwoRunNumber  = "4815162342"
)

type pageTwoSent struct {
	sql  string
	args []any
}

type pageTwoRecorder struct {
	*storetest.StatementRecorder
	mu   sync.Mutex
	sent []pageTwoSent
}

func (r *pageTwoRecorder) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	r.sent = append(r.sent, pageTwoSent{sql: data.SQL, args: slices.Clone(data.Args)})
	r.mu.Unlock()
	return r.StatementRecorder.TraceQueryStart(ctx, conn, data)
}

func (r *pageTwoRecorder) mark() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sent)
}

func (r *pageTwoRecorder) since(mark int) []pageTwoSent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sent[mark:])
}

type pageTwoReranks struct {
	mu     sync.Mutex
	inputs []string
}

func (r *pageTwoReranks) rerank(_ context.Context, query string, inputs []rerank.Input) ([]int, error) {
	encoded, err := json.Marshal(inputs)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.inputs = append(r.inputs, query+" "+string(encoded))
	r.mu.Unlock()
	order := make([]int, len(inputs))
	for at := range order {
		order[at] = len(inputs) - 1 - at
	}
	return order, nil
}

func (r *pageTwoReranks) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	taken := r.inputs
	r.inputs = nil
	return taken
}

type pageTwoWorld struct {
	handler  http.Handler
	database *store.Store
	deps     core.Deps
	served   *api.ServerForTest
	recorder *pageTwoRecorder
	roles    atomic.Pointer[storetest.RequestRoles]
	embedder *apitest.FakeEmbedder
	reranks  pageTwoReranks
	requests bool
	judged   context.Context
}

func newPageTwoWorld(t *testing.T, requests bool) *pageTwoWorld {
	t.Helper()
	w := &pageTwoWorld{recorder: &pageTwoRecorder{StatementRecorder: &storetest.StatementRecorder{}}, embedder: &apitest.FakeEmbedder{}, requests: requests}
	w.roles.Store(&storetest.RequestRoles{})
	options := testserver.TestServerOptions{Tracer: w.recorder, SearchTestOptions: apitest.SearchTestOptions{Embedder: w.embedder, MeaningVectorArms: true,
		Reranking: core.SearchReranking{Client: rerankForTest(w.reranks.rerank), Timeout: 10 * time.Second}}}
	if requests {
		options.Register = testserver.BesideRequests(t, w.roles.Load, storetest.Request, api.RegisterForTest)
	}
	w.handler, w.database, w.deps, w.served = testserver.NewRegisteredTestServer(t, options)
	testserver.SeedMember(t, w.database, w.deps, pageTwoFull, "full", "")
	return w
}

func (w *pageTwoWorld) settle(t *testing.T) {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, w.served)
	testserver.WindowOwedOwners(t, w.deps)
	apitest.ProcessAllPending(t, w.database, w.embedder)
	apitest.DrainSearchItems(t, t.Context(), w.database)
}

func (w *pageTwoWorld) lists(one bool) {
	w.served.Deps.SearchOneKeywordList, w.served.Deps.SearchOneListRestricted = one, one
}

func (w *pageTwoWorld) fillEquality(t *testing.T) {
	t.Helper()
	host := apitest.CreateInteractionIssue(t, w.handler, "HOME", "Harbour lantern survey",
		"Notes on the harbour lantern survey, logged as run "+pageTwoRunNumber+".\n\nThe lantern rota is kept in the north shed.")
	apitest.CreateInteractionIssue(t, w.handler, "SIDE", "Lantern rota for the quay", "Who lights the lantern at the quay each night.")
	apitest.CreateSearchIssue(t, w.handler, "HOME", "Harbour tide tables", "")
	for _, body := range []string{"The lantern on the north quay is lit at dusk.", "A note on the harbour lantern and its rota.",
		"The lantern glass is cracked; see run " + pageTwoRunNumber + "."} {
		apitest.SearchComment(t, w.handler, host.Key, "alice", body)
	}
	ask := apitest.CreateSearchAsk(t, w.handler, host.Key, "Where is the harbour lantern kept?", "North shed", "South shed")
	apitest.AnswerSearchAsk(t, w.handler, ask, map[string]any{"text": "In the north shed, beside the lantern oil."})
	document := testserver.CreateProjectDocument(t, w.handler, "HOME", "Lantern handbook",
		"# Lantern handbook\n\nThe harbour lantern handbook.\n\n## Lighting\n\nLight the lantern at dusk.\n").ID
	edit := apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v2/artifacts/"+document+"/edits",
		apitest.InsertAtEnd(":::ask{#lamp}\nIs the lantern handbook current?\n:::"), "alice")
	apitest.RequireTaken(t, "write an ask block into the handbook", edit, http.StatusOK)
	comment := apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v1/artifacts/"+document+"/comments",
		map[string]any{"body": "On the lantern handbook's lighting section."}, "alice")
	apitest.RequireTaken(t, "comment on the handbook", comment, http.StatusCreated)
	testserver.AwaitBackgroundWrites(t, w.served)
	apitest.SettleNow(t, w.deps.Docs.(*docs.Service), w.database, document)
	w.settle(t)
	apitest.FillMeaningVectors(t, t.Context(), w.database)
	graphs(t, w.database)
}

type pageTwoAnswer struct {
	body          string
	reranks       []string
	ranked, meant int
}

func pageTwoUnscored(value any) any {
	switch value := value.(type) {
	case map[string]any:
		kept := map[string]any{}
		for key, inner := range value {
			if key != "score" {
				kept[key] = pageTwoUnscored(inner)
			}
		}
		return kept
	case []any:
		kept := make([]any, len(value))
		for at, inner := range value {
			kept[at] = pageTwoUnscored(inner)
		}
		return kept
	}
	return value
}

func (w *pageTwoWorld) search(t *testing.T, login, query string, headers map[string]string) pageTwoAnswer {
	t.Helper()
	w.roles.Store(&storetest.RequestRoles{})
	mark := w.recorder.mark()
	request := apitest.SearchAs("/api/v2/search-results?"+query, login, "")
	if w.judged != nil {
		request = request.WithContext(w.judged)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response := apitest.ServeSearch(w.handler, request)
	if response.Code != http.StatusOK {
		t.Fatalf("%s for %s: the search answered %d %s, want 200", query, login, response.Code, response.Body)
	}
	if w.requests {
		w.roles.Load().Require(t, query+" for "+login, store.RequestRole)
	}
	body := apitest.DecodeBody[map[string]any](t, response)
	delete(body, "search_id")
	delete(body, "took_ms")
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	answer := pageTwoAnswer{body: string(encoded), reranks: w.reranks.take()}
	keyword, meaning := searchkit.SearchRankKeysTextsForTest()
	for _, sent := range w.recorder.since(mark) {
		switch {
		case slices.Contains(keyword, sent.sql):
			answer.ranked++
		case slices.Contains(meaning, sent.sql):
			answer.ranked++
			answer.meant++
		}
	}
	return answer
}

func pageTwoScreened(t *testing.T, served *api.ServerForTest, database *store.Store, login, text string) *searchkit.SearchTrace {
	t.Helper()
	viewer, err := access.Resolve(t.Context(), database.Pool, model.BrowserActor(login))
	if err != nil {
		t.Fatalf("resolve what %s may read: %v", login, err)
	}
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{
		Text: text, KeywordsOnly: true, Limit: searchkit.SearchDefaultLimit, Viewer: viewer, Who: model.BrowserActor(login),
	})
	trace := searchkit.NewSearchTrace()
	handler := served.OnRequestPool(func(rw http.ResponseWriter, r *http.Request) {
		ctx := searchkit.WithSearchTrace(core.WithHeldViewer(r.Context(), viewer), trace)
		var role string
		if err := pgx.BeginFunc(ctx, served.StoreOf(ctx).Pool, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `select current_user::text`).Scan(&role)
		}); err != nil || role != store.RequestRole {
			t.Errorf("the search of %s runs as %q, %v; want %s", login, role, err, store.RequestRole)
		}
		if _, err := api.ServerRunSearchForTest(served, ctx, directSearchOrigin(), parameters); err != nil {
			t.Errorf("the search of %q as %s on the request pool: %v", text, login, err)
		}
		rw.WriteHeader(http.StatusNoContent)
	})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, testserver.WithAdmittedCaller(t, served, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/search", nil, login)))
	apitest.WantStatus(t, "the search of "+login+" on the request pool", recorder, http.StatusNoContent)
	return trace
}

// TestThePageInTwoStatementsAnswersAsTheSingleStatement: for a full member who sees every project, each search of a corpus of
// issues, documents with an issue, comments and asks with blocks, through GET /api/v2/search-results on the request pool under
// the row policies, answers the same body with the page in two statements as with the single statement: the hits, their
// order, the total and whether it is capped, the page, the snippets, the passage links and the blocks. So does each search
// with the one keyword list and with the lists of each kind, without and with the meaning arms, reranked, and of a run
// number, and the reranker reads the same texts.
//
// Control: the single statement sends no step that ranks keys, and the page in two sends one for each search, a step of the
// meaning pages for some search with the meaning arms.
func TestThePageInTwoStatementsAnswersAsTheSingleStatement(t *testing.T) {
	t.Parallel()
	w := newPageTwoWorld(t, true)
	w.fillEquality(t)
	queries := []string{"q=lantern", "q=harbour+lantern", "q=%22harbour+lantern%22", "q=lantern+-rota", "q=" + pageTwoRunNumber,
		"q=lantern&kind=comment", "q=lantern&kind=ask", "q=lantern&kind=document", "q=lantern&project=HOME",
		"q=lantern&limit=2", "q=lantern&limit=2&offset=2"}
	arms := []struct {
		name    string
		headers map[string]string
	}{
		{"keywords", nil},
		{"the meaning arms", map[string]string{searchkit.MeaningVectorArmsHeader: "on"}},
		{"reranked", map[string]string{searchkit.RerankerHeader: "on"}},
	}
	var split, meant, reranked int
	for _, one := range []bool{false, true} {
		w.lists(one)
		for _, arm := range arms {
			for _, query := range queries {
				what := fmt.Sprintf("%s with one keyword list %t, %s", query, one, arm.name)
				w.served.Hooks.SearchPageInOne = true
				whole := w.search(t, pageTwoFull, query, arm.headers)
				w.served.Hooks.SearchPageInOne = false
				two := w.search(t, pageTwoFull, query, arm.headers)
				if two.body != whole.body {
					t.Errorf("%s: the page in two statements answers\n%s\nwant the single statement's\n%s", what, two.body, whole.body)
				}
				if !slices.Equal(two.reranks, whole.reranks) {
					t.Errorf("%s: with the page in two statements the reranker reads\n%v\nwant the single statement's\n%v", what, two.reranks, whole.reranks)
				}
				if whole.ranked != 0 {
					t.Errorf("control: %s: the single statement sends %d steps that rank keys, want none", what, whole.ranked)
				}
				if two.ranked > 0 {
					split++
				}
				meant += two.meant
				reranked += len(whole.reranks)
				if query == "q=lantern" && arm.headers == nil {
					for _, kind := range []string{"issue", "document", "comment", "ask"} {
						if !strings.Contains(whole.body, `"kind":"`+kind+`"`) {
							t.Errorf("control: %s finds no %s: %s", what, kind, whole.body)
						}
					}
				}
			}
		}
	}
	if searches := 2 * len(arms) * len(queries); split != searches || meant == 0 || reranked == 0 {
		t.Errorf("control: %d of %d searches sent a step that ranks keys, %d a step of the meaning pages, and the reranker read %d lists; want all, some and some",
			split, searches, meant, reranked)
	}
}

type pageTwoPage struct {
	shown       string
	SearchID    string `json:"search_id"`
	Items       []struct{ Kind, ID string }
	Total       int
	TotalCapped bool `json:"total_capped"`
}

func pageTwoRead(t *testing.T, handler http.Handler, login, target string) pageTwoPage {
	t.Helper()
	response := apitest.ServeSearch(handler, apitest.SearchAs(target, login, "dispatch/1.4.0 (routes)"))
	if response.Code != http.StatusOK {
		t.Fatalf("%s for %s: the search answered %d %s, want 200", target, login, response.Code, response.Body)
	}
	var page pageTwoPage
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	body := apitest.DecodeBody[map[string]any](t, response)
	delete(body, "search_id")
	delete(body, "took_ms")
	shown, err := json.Marshal(pageTwoUnscored(body))
	if err != nil {
		t.Fatal(err)
	}
	page.shown = string(shown)
	return page
}

func (page pageTwoPage) holds(ids []string) []string {
	var held []string
	for _, item := range page.Items {
		if slices.Contains(ids, item.ID) {
			held = append(held, item.ID)
		}
	}
	return held
}

func pageTwoLabel(t *testing.T, database *store.Store, ids []string, project string) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `update search_items set project_key = $1 where kind = 'comment' and id = any($2::text[])`, project, ids)
	if err != nil || tag.RowsAffected() != int64(len(ids)) {
		t.Fatalf("put %d comments' search items in %s: %v (put %d)", len(ids), project, err, tag.RowsAffected())
	}
}

func pageTwoHide(t *testing.T, database *store.Store, ids []string) {
	t.Helper()
	storetest.HideFromRequests(t, database, "comments",
		`id = any('{`+strings.Join(ids, ",")+`}'::uuid[]) and strpos(current_query(), `+store.QuoteLiteral(bm25ReadSQLStart)+`) = 0`)
}

// TestHiddenCommentsPastThePickChangeNoAnswerOfThePageInTwo: rita, limited to OPEN, searches by keywords alone beside more
// comments of OPEN than the pick reads of one kind, and than the one keyword list reads, that the role of requests does not
// read and that match better than ten comments and three issues of OPEN that she reads. On the one keyword list and on the
// list of each kind, her answer beside the request pool (its hits and their order, the total, whether it is capped, how
// many are reachable and the page) is her answer once those comments stand in VAULT's search items, where her pick does not
// reach them, and the caller's screen reads the pick again, more than once. Her comment page holds the ten she reads.
//
// Control: on the tables' owner's pool, where only the server's own check holds, her first comment hit is one of the
// hidden.
func TestHiddenCommentsPastThePickChangeNoAnswerOfThePageInTwo(t *testing.T) {
	t.Parallel()
	hiddenCount := max(contracts.SearchKindDepth, searchkit.SearchKeywordListRows) + 20
	for _, path := range limitedMemberPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			w := newSearchRoutesWorld(t, path.options)
			for n := range 3 {
				apitest.CreateSearchIssue(t, w.f.Handler, "OPEN", fmt.Sprintf("The marlinspike survey of the north quay, part %d", n+1), "")
			}
			visible := w.seedComments(t, "OPEN-1", 10, quayComment)
			hidden := w.seedComments(t, "OPEN-1", hiddenCount, betterComment)
			on := w.limitedWithRowSecurity(t)
			pageTwoHide(t, w.f.Database, hidden)
			for _, query := range []string{"q=marlinspike&keywords_only=true", "q=marlinspike&kind=comment&keywords_only=true"} {
				target := "/api/v2/search-results?" + query
				pageTwoLabel(t, w.f.Database, hidden, "OPEN")
				owned := pageTwoRead(t, w.byRule, searchRoutesRestricted, target)
				if first := slices.IndexFunc(owned.Items, func(item struct{ Kind, ID string }) bool { return item.Kind == "comment" }); first < 0 || !slices.Contains(hidden, owned.Items[first].ID) {
					t.Fatalf("control: %s: on the tables' owner's pool rita's hits are %v, want a hidden comment as the first comment", query, owned.Items)
				}
				var planted, twin pageTwoPage
				on.RequireRole(t, "GET "+target, func() { planted = pageTwoRead(t, w.f.Handler, searchRoutesRestricted, target) })
				trace := pageTwoScreened(t, w.f.Served, w.f.Database, searchRoutesRestricted, "marlinspike")
				if rounds := trace.CallerScreenRounds["pick"]; rounds <= 1 {
					t.Errorf("%s: the caller's screen read the pick %d times (dropped %d), want more than once", query, rounds, trace.CallerScreenDropped["pick"])
				}
				if held := planted.holds(hidden); len(held) != 0 {
					t.Errorf("%s: rita's answer holds %d hidden comments: %v", query, len(held), held)
				}
				if held := planted.holds(visible); strings.Contains(query, "kind=comment") && len(held) != len(visible) {
					t.Errorf("%s: rita's comment page holds %d of the %d comments she reads: %v", query, len(held), len(visible), planted.Items)
				}
				pageTwoLabel(t, w.f.Database, hidden, "VAULT")
				on.RequireRole(t, "GET "+target, func() { twin = pageTwoRead(t, w.f.Handler, searchRoutesRestricted, target) })
				if planted.shown != twin.shown {
					t.Errorf("%s: beside the hidden comments rita's answer is\n%s\nwant her answer without them\n%s", query, planted.shown, twin.shown)
				}
			}
		})
	}
}

// TestThePageInTwoCountsOnlyTheMatchesTheCallerSees: rita, limited to OPEN, searches by keywords alone for a word that 700
// comments of OPEN hold that she reads, and 1,002 more of OPEN that the role of requests does not read, while the server's
// own check lets them through. On the one keyword list, where the list itself counts its matches, and on the list of each
// kind, her total beside the request pool is 700 and not capped, for the word alone, of an author, and in OPEN named. Once
// 1,001 comments that she reads hold the word, each of her totals is capped.
//
// Control: on the tables' owner's pool, where only the server's own check holds, each of her totals is capped, and where
// she names no project her keywords are read on the list of the path.
func TestThePageInTwoCountsOnlyTheMatchesTheCallerSees(t *testing.T) {
	t.Parallel()
	targets := []string{"/api/v2/search-results?q=quillon&keywords_only=true", "/api/v2/search-results?q=quillon&author=alice&keywords_only=true",
		"/api/v2/search-results?q=quillon&project=OPEN&keywords_only=true"}
	for _, path := range limitedMemberPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			w := newSearchRoutesWorld(t, path.options)
			w.seedComments(t, "OPEN-1", 700, "A quillon remark on the north quay.")
			hidden := w.seedComments(t, "OPEN-1", contracts.SearchTotalCap+2, "A quillon remark on the hold.")
			on := w.limitedWithRowSecurity(t)
			pageTwoHide(t, w.f.Database, hidden)
			read := func(target string) (page pageTwoPage) {
				on.RequireRole(t, "GET "+target, func() { page = pageTwoRead(t, w.f.Handler, searchRoutesRestricted, target) })
				api.ServerDetachedForTest(w.f.Served).Wait()
				record := oneSearchRecord(t, w.f.Database, "id = $1::uuid", page.SearchID)
				if !strings.Contains(target, "project=") && !slices.ContainsFunc(record.Steps, func(step searchkit.SearchStep) bool {
					return step.Name == searchkit.SearchStepBM25ReadForTest && strings.HasPrefix(step.Path, searchkit.SearchKeywordListPathPrefix) == path.oneList
				}) {
					t.Errorf("control: %s: rita's search record holds the steps %+v, want its keywords read %s", target, record.Steps, path.name)
				}
				return page
			}
			for _, target := range targets {
				if got := read(target); got.Total != 700 || got.TotalCapped {
					t.Errorf("%s: rita's total is %d (capped %t), want 700, not capped", target, got.Total, got.TotalCapped)
				}
				if owned := pageTwoRead(t, w.byRule, searchRoutesRestricted, target); owned.Total != contracts.SearchTotalCap || !owned.TotalCapped {
					t.Errorf("control: %s: on the tables' owner's pool rita's total is %d (capped %t), want %d, capped", target, owned.Total, owned.TotalCapped, contracts.SearchTotalCap)
				}
			}
			w.seedComments(t, "OPEN-1", contracts.SearchTotalCap+1-700, "A later quillon remark on the north quay.")
			apitest.DrainSearchItems(t, t.Context(), w.f.Database)
			for _, target := range targets {
				if got := read(target); got.Total != contracts.SearchTotalCap || !got.TotalCapped {
					t.Errorf("%s: with %d comments that she reads, rita's total is %d (capped %t), want %d, capped",
						target, contracts.SearchTotalCap+1, got.Total, got.TotalCapped, contracts.SearchTotalCap)
				}
			}
		})
	}
}

// TestAPhraseAndAnExcludedWordChangeNoAnswerOfThePageInTwoBesideHiddenComments: rita, limited to OPEN, searches by keywords
// alone for a phrase and for a word without another, beside more comments of OPEN than the pick reads of one kind, and
// than the one keyword list reads, that the role of requests does not read while the server's own check lets them through,
// and that match better than ten comments of OPEN that she reads. On the one keyword list and on the list of each kind, her
// answer beside the request pool (its hits and their order, the total, whether it is capped, how many are reachable and the
// page) is her answer once those comments stand in VAULT's search items, where her pick does not reach them, and it holds
// none of them.
//
// Control: on the tables' owner's pool, where only the server's own check holds, her first comment hit is one of the hidden.
func TestAPhraseAndAnExcludedWordChangeNoAnswerOfThePageInTwoBesideHiddenComments(t *testing.T) {
	t.Parallel()
	hiddenCount := max(contracts.SearchKindDepth, searchkit.SearchKeywordListRows) + 20
	for _, path := range limitedMemberPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			w := newSearchRoutesWorld(t, path.options)
			w.seedComments(t, "OPEN-1", 10, "The aurora lights the north quay at night.")
			w.seedComments(t, "OPEN-1", 5, "The aurora seen from the ferry, far from the north quay.")
			hidden := w.seedComments(t, "OPEN-1", hiddenCount, "The aurora aurora over the north quay, the north quay.")
			on := w.limitedWithRowSecurity(t)
			pageTwoHide(t, w.f.Database, hidden)
			for _, query := range []string{"q=%22north+quay%22&keywords_only=true", "q=aurora+-ferry&keywords_only=true",
				"q=%22north+quay%22&kind=comment&keywords_only=true", "q=aurora+-ferry&kind=comment&keywords_only=true"} {
				target := "/api/v2/search-results?" + query
				pageTwoLabel(t, w.f.Database, hidden, "OPEN")
				owned := pageTwoRead(t, w.byRule, searchRoutesRestricted, target)
				if first := slices.IndexFunc(owned.Items, func(item struct{ Kind, ID string }) bool { return item.Kind == "comment" }); first < 0 || !slices.Contains(hidden, owned.Items[first].ID) {
					t.Fatalf("control: %s: on the tables' owner's pool rita's hits are %v, want a hidden comment as the first comment", query, owned.Items)
				}
				var planted, twin pageTwoPage
				on.RequireRole(t, "GET "+target, func() { planted = pageTwoRead(t, w.f.Handler, searchRoutesRestricted, target) })
				if held := planted.holds(hidden); len(held) != 0 {
					t.Errorf("%s: rita's answer holds %d hidden comments: %v", query, len(held), held)
				}
				pageTwoLabel(t, w.f.Database, hidden, "VAULT")
				on.RequireRole(t, "GET "+target, func() { twin = pageTwoRead(t, w.f.Handler, searchRoutesRestricted, target) })
				if planted.shown != twin.shown {
					t.Errorf("%s: beside the hidden comments rita's answer is\n%s\nwant her answer without them\n%s", query, planted.shown, twin.shown)
				}
			}
		})
	}
}
