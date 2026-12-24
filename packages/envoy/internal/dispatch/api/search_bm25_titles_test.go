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
	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/sqltest"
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
		read, err := readBM25ForTest(ctx, tx, searchroutes.SearchParameters{Text: c.q, Limit: searchroutes.SearchDefaultLimit, Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: sqltest.EveryProjectViewer}, time.Minute)
		_ = tx.Rollback(ctx)
		if err != nil {
			t.Fatalf("read %q: %v", c.q, err)
		}
		var titled []string
		for i := range read.ids {
			if read.lists[i] == searchroutes.SearchListTitle {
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
		parameters := searchroutes.SearchParameters{Text: c.q, Kinds: issues, Limit: searchroutes.SearchDefaultLimit, Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: sqltest.EveryProjectViewer}
		text, path := bm25ReadOf(t, database, parameters)
		read := bm25ReadAnswerOf(t, ctx, database, text, path, parameters)
		titled := 0
		for _, list := range read.lists {
			if list == searchroutes.SearchListTitle {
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
		if scan.Relation != "search_items" || (scan.Node.Type != "Tid Scan" && !strings.HasPrefix(scan.Node.Index, searchroutes.SearchBM25NameIndex)) {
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

func rankedTitleScansAlone(t testing.TB, read string, parameters searchroutes.SearchParameters) string {
	t.Helper()
	window := searchroutes.SearchSince
	if parameters.Until != nil {
		window = searchroutes.SearchUntil
	}
	few, ranked := searchroutes.SearchBM25TitleTests(searchroutes.SearchBM25NameQuery(searchroutes.SearchBM25ReadParams(window)))
	if !strings.Contains(read, ranked) || !strings.Contains(read, few) {
		t.Fatalf("the read's text does not hold both tests of its title scans:\n%s", read)
	}
	return strings.ReplaceAll(strings.ReplaceAll(read, ranked, "true"), few, "false")
}

func bm25ReadAnswerOf(t testing.TB, ctx context.Context, database *store.Store, read string, path searchroutes.SearchBM25Path, parameters searchroutes.SearchParameters) searchBM25Read {
	t.Helper()
	drainSearchItems(t, ctx, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the bm25 read's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	engine, err := readSearchEngine(ctx, tx, parameters.Text)
	if err != nil {
		t.Fatalf("read %q: %v", parameters.Text, err)
	}
	if _, err := tx.Exec(ctx, searchroutes.SearchBM25ReadPlanSettings); err != nil {
		t.Fatalf("%s: %v", searchroutes.SearchBM25ReadPlanSettings, err)
	}
	_, names := parameters.Bm25Read(path)
	rows, err := tx.Query(ctx, read, searchBM25ReadArguments(parameters, engine, names)...)
	if err != nil {
		t.Fatalf("run the bm25 read for %q: %v", parameters.Text, err)
	}
	answer, err := scanBM25Read(rows, engine)
	if err != nil {
		t.Fatalf("run the bm25 read for %q: %v", parameters.Text, err)
	}
	return answer
}

func bm25ReadReplacingOwnerFilter(tb testing.TB, read string, replace func(filter string) string) string {
	tb.Helper()
	filter := searchroutes.SearchBM25OwnerFilter(searchroutes.SearchOneProject, searchroutes.SearchParam(searchroutes.SearchBM25ReadParams(searchroutes.SearchSince).Viewer))
	if !strings.Contains(read, filter) {
		tb.Fatal("the BM25 read holds no owner filter to replace")
	}
	replaced := replace(filter)
	if replaced == filter {
		tb.Fatal("the replacement leaves the BM25 read's owner filter as it is")
	}
	return strings.ReplaceAll(read, filter, replaced)
}

func bm25ReadWithoutOwnerFilter(tb testing.TB, read string) string {
	tb.Helper()
	return bm25ReadReplacingOwnerFilter(tb, read, func(string) string {
		return "($2::text is not null and " + searchroutes.SearchParam(searchroutes.SearchBM25ReadParams(searchroutes.SearchSince).Viewer) + "::text is not null)"
	})
}
