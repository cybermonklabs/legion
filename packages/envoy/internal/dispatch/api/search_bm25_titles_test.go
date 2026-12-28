package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestTheBestTextLeadsAmongNamesThatScoreAlike(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	best := createInteractionIssue(t, handler, "RTIED", "Orrery 0", "Orrery orrery orrery: the orrery's gears, the orrery's case.")
	for i := 1; i < 20; i++ {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "RTIED", "title": fmt.Sprintf("Orrery %d", i), "force": true,
			"spec": fmt.Sprintf("A note on the gears, %d, of the orrery and of the clock tower beside it.", i),
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create issue %d: status=%d body=%s", i, response.Code, response.Body.String())
		}
	}
	for _, mode := range []string{"true", "false"} {
		body := searchResponse(t, handler, url.Values{"q": {"orrery"}, "kind": {"issue"}, "project": {"RTIED"}, "keywords_only": {mode}}.Encode())
		if len(body.Results) == 0 || body.Results[0].ID != best.Key {
			first := ""
			if len(body.Results) > 0 {
				first = body.Results[0].ID
			}
			t.Fatalf("keywords_only=%s: q=orrery leads with %q; want %s, whose text holds the word most among twenty issues whose names score alike", mode, first, best.Key)
		}
	}
}

func TestTheTitleListReadsTheQueryAsANameIsWritten(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	wellKnown := createInteractionIssue(t, handler, "RNAME", "Well-known controller", "")
	nodeJS := createInteractionIssue(t, handler, "RNAMEB", "Node.js runtime notes", "")
	stateOfTheArt := createInteractionIssue(t, handler, "RNAMEC", "State of the Art", "")
	alphaBeta := createInteractionIssue(t, handler, "RNAMED", "Alpha Beta controller", "")
	ctx := t.Context()
	drainSearchItems(t, ctx, database)
	for _, c := range []struct{ q, key string }{
		{"well-known controller", wellKnown.Key},
		{wellKnown.Key + " controller", wellKnown.Key},
		{"node.js runtime", nodeJS.Key},
		{`"state of the art" - 3`, stateOfTheArt.Key},
		{"Alpha\u2003Beta controller", alphaBeta.Key},
		{"Alpha\u3000Beta controller", alphaBeta.Key},
	} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		setSearchReader(t, ctx, tx, everyProjectViewer)
		read, err := readBM25ForTest(ctx, tx, searchParameters{text: c.q, limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}, time.Minute)
		_ = tx.Rollback(ctx)
		if err != nil {
			t.Fatalf("read %q: %v", c.q, err)
		}
		var titled []string
		for i := range read.ids {
			if read.lists[i] == searchListTitle {
				titled = append(titled, read.kinds[i]+"/"+read.ids[i])
			}
		}
		if !slices.Contains(titled, "issue/"+c.key) {
			t.Errorf("q=%q: the title list holds %v; want the issue %s, whose name holds every word", c.q, titled, c.key)
		}
	}
}

func TestATitleListReadsOnlyTheNamesThatHoldEveryWord(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	createInteractionIssue(t, handler, "RTITLES", "Ledger survey", "")
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'RTITLES-' || n, 'RTITLES', n, case when n <= 3 then 'Orrery gears ' || n else 'Orrery survey ' || n end,
		       '{"kind":"user","id":"alice"}', 'U' || n
		  from generate_series(2, $1::int + 1) n`, 3*contracts.SearchKindDepth); err != nil {
		t.Fatalf("write the issues: %v", err)
	}
	drainSearchItems(t, ctx, database)
	issues, _ := parseSearchKinds([]string{"issue"})
	for _, c := range []struct {
		q      string
		titled int
	}{{"orrery gears", 2}, {"orrery", contracts.SearchKindDepth}} {
		parameters := searchParameters{text: c.q, kinds: issues, limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
		text, path := bm25ReadOf(t, database, parameters)
		read := bm25ReadAnswerOf(t, ctx, database, text, path, parameters)
		titled := 0
		for _, list := range read.lists {
			if list == searchListTitle {
				titled++
			}
		}
		if titled != c.titled {
			t.Errorf("q=%q: the title list holds %d issues; want %d, the names that hold every word up to the depth", c.q, titled, c.titled)
		}
		ranked := rankedTitleScansAlone(t, text, parameters)
		name := fmt.Sprintf("q=%q", c.q)
		requireTitleScansHoldNoNameBack(t, name, explainBM25Read(t, ctx, database, "explain (analyze, buffers, format json) ", text, path, parameters), titled)
		if c.titled < contracts.SearchKindDepth {
			control := explainBM25Read(t, ctx, database, "explain (analyze, buffers, format json) ", ranked, path, parameters)
			explaintest.RequireControlFails(t, name+" through the ordered title scans alone", "the control",
				"a title list that reads only the names holding every word from one that reads every name holding any", control,
				func(tb testing.TB) {
					requireTitleScansHoldNoNameBack(tb, name+" through the ordered title scans alone", control, titled)
				})
		}
	}
}

func requireTitleScansHoldNoNameBack(tb testing.TB, name string, plan json.RawMessage, titled int) {
	tb.Helper()
	var read, heldBack float64
	for _, scan := range explaintest.ScanReads(tb, plan) {
		if scan.Relation != "search_items" || (scan.Node.Type != "Tid Scan" && !strings.HasPrefix(scan.Node.Index, searchBM25NameIndex)) {
			continue
		}
		read += scan.RowsRead
		heldBack += scan.Node.Loops * scan.Node.RowsRemovedByFilter
	}
	tb.Logf("%s: the title scans read %.0f rows of search_items and held back %.0f for a title list of %d", name, read, heldBack, titled)
	switch {
	case read < float64(titled) || titled == 0:
		tb.Errorf("%s: the title scans read %.0f rows of search_items for a title list of %d, so the plan is no read of the list:\n%s",
			name, read, titled, explaintest.Outline(tb, plan))
	case heldBack > 0:
		tb.Errorf("%s: the title scans held back %.0f of the %.0f names they read, each one that lacks a word of the query; want none:\n%s",
			name, heldBack, read, explaintest.Outline(tb, plan))
	}
}

func rankedTitleScansAlone(t testing.TB, read string, parameters searchParameters) string {
	t.Helper()
	window := searchSince
	if parameters.until != nil {
		window = searchUntil
	}
	p := searchBM25ReadParams(window)
	few, ranked := searchBM25TitleTestsFor(parameters.projectScope(), parameters.kinds.candidateKinds(), p, searchBM25NameQuery(p))
	if !strings.Contains(read, ranked) || !strings.Contains(read, few) {
		t.Fatalf("the read's text does not hold both tests of its title scans:\n%s", read)
	}
	return strings.ReplaceAll(strings.ReplaceAll(read, ranked, "true"), few, "false")
}

func bm25ReadAnswerOf(t testing.TB, ctx context.Context, database *store.Store, read string, path searchBM25Path, parameters searchParameters) searchBM25Read {
	t.Helper()
	drainSearchItems(t, ctx, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the bm25 read's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	setSearchReader(t, ctx, tx, parameters.viewer)
	engine, err := readSearchEngine(ctx, tx, parameters.text)
	if err != nil {
		t.Fatalf("read %q: %v", parameters.text, err)
	}
	if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
		t.Fatalf("%s: %v", searchBM25ReadPlanSettings, err)
	}
	_, names := parameters.bm25Read(path)
	if strings.Contains(read, searchOwnerReplacement) || strings.Contains(read, searchLabelReplacement) {
		read = expandSearchCandidateStatements(t, ctx, tx, read)
	}
	rows, err := tx.Query(ctx, read, searchBM25ReadArguments(parameters, engine, names)...)
	if err != nil {
		t.Fatalf("run the bm25 read for %q: %v", parameters.text, err)
	}
	answer, err := scanBM25Read(rows, engine)
	if err != nil {
		t.Fatalf("run the bm25 read for %q: %v", parameters.text, err)
	}
	return answer
}

func bm25ReadReplacingOwnerFilter(tb testing.TB, read string, replace func(filter string) string) string {
	tb.Helper()
	filter := `((s.subject_project = any((select public.dispatch_viewer_projects())::text[])))`
	replacement := replace(filter)
	if replacement == filter {
		tb.Fatal("the control did not change the stored protection")
	}
	return searchOwnerReplacement + replacement + " */\n" + read
}

func bm25ReadWithoutOwnerFilter(tb testing.TB, read string) string {
	tb.Helper()
	return bm25ReadReplacingOwnerFilter(tb, read, func(string) string {
		return "($2::text is not null and " + searchParam(searchBM25ReadParams(searchSince).viewer) + "::text is not null)"
	})
}
