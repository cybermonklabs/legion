package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// searchHitOf is the hit of the ask askID that a search for query answers with its trees, at cut
// where cut is not nil.
func searchHitOf(t *testing.T, handler http.Handler, query, askID string, cut *asof.Cut) displaymodel.SearchResult {
	t.Helper()
	target := "/api/v1/search?" + url.Values{"q": {query}}.Encode()
	if cut != nil {
		target = withAsOf(t, target, *cut)
	}
	response := decodeBody[displaymodel.SearchResponse](t, treesRequest(t, handler, target, true))
	for _, result := range response.Results {
		if result.Kind == "ask" && result.ID == askID {
			return result
		}
	}
	t.Fatalf("GET %s found no hit of the ask %s: %+v", target, askID, response.Results)
	return displaymodel.SearchResult{}
}

// requireSingleSnippetRead states that hit's snippet tree is the one read of its snippet in the
// base grammar, the read an ordinary build gives a block ask's snippet. Where the snippet holds a
// dollar, the tree also holds no formula, so a break of the base grammar that moved the reading
// compared with would still fail it, as requireFlatTree does.
func requireSingleSnippetRead(t *testing.T, what string, hit displaymodel.SearchResult) {
	t.Helper()
	snippet := snippetText(hit.Snippet)
	want := pmdoc.DisplaySnippetJSON(snippet, markStart, markEnd, pmdoc.DisplayLatest, pmdoc.DisplayFlatTextGrammar())
	if got := sameShape(t, json.RawMessage(hit.SnippetTree)); !bytes.Equal(got, sameShape(t, want)) {
		t.Fatalf("%s drew\n\t%s\nwant the one read of %q\n\t%s", what, got, snippet, want)
	}
	if strings.Contains(snippet, "$") {
		if sources := mathCutTreeSources(t, hit.SnippetTree); len(sources) != 0 {
			t.Fatalf("%s drew the formulas %q in %s, want each dollar of %q as itself", what, sources, hit.SnippetTree, snippet)
		}
	}
}

// A block ask's search snippet draws each piece of the ask's text as the ask draws that piece: its
// question and options as their document's flat text, a dollar the document escapes drawing as
// itself, unless the document's own text holds a formula there, and the answerer's own words as
// the request that wrote them was read. So on a build that creates math, a hit of the ask whose
// question's `\$n\$` is escaped in its document and whose answer reads `Use $x$` draws `$n$` as
// its characters and `x` as one formula, whichever of their words the search matched, and a hit
// of the ask whose question holds the formula `$y$` draws `y` as that formula, at the present and
// at a cut alike. An ordinary build draws every snippet as the one read of its text it always gave.
func TestASearchSnippetOfABlockAskDrawsEachPieceInItsOwnGrammar(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, creating bool) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		database.TextVersionsReachMargin = asOfReachMargin
		issue, escaped := seedBlockAsk(t, handler, "Snippet pieces", "cost",
			":::ask{#cost urgency=\"med\"}\nCost \\$n\\$ quarterly?\n\n- Pay\n- Wait\n:::\n", "Cost $n$ quarterly?")
		answerSearchAsk(t, handler, escaped, map[string]any{"selected": []string{"Pay"}, "text": "Use $x$"})
		price := "Price $y$ today?"
		if creating {
			price = "Price y today?"
		}
		formula := insertBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "price",
			":::ask{#price urgency=\"med\"}\nPrice $y$ today?\n\n- Yes\n- No\n:::\n", price)

		requireSnippets := func(t *testing.T, cut *asof.Cut) {
			t.Helper()
			for _, query := range []string{"use", "quarterly"} {
				hit := searchHitOf(t, handler, query, escaped, cut)
				what := "the snippet tree of the search for " + query
				words := strings.NewReplacer(markStart, "", markEnd, "").Replace(snippetText(hit.Snippet))
				if words != "Cost $n$ quarterly? Pay Wait Use $x$ Pay" {
					t.Fatalf("the snippet of the search for %s reads %q, want the question's $n$ and the answer's Use $x$", query, words)
				}
				if !creating {
					requireSingleSnippetRead(t, what, hit)
					continue
				}
				tree := json.RawMessage(hit.SnippetTree)
				if sources := mathCutTreeSources(t, hit.SnippetTree); !slices.Equal(sources, []string{"x"}) {
					t.Fatalf("%s holds the formulas %q, want the answer's x alone: %s", what, sources, tree)
				}
				if text := treeText(t, tree); text != "Cost $n$ quarterly? Pay Wait Use x Pay" {
					t.Fatalf("%s reads %q, want the question's $n$ as its characters and the answer's x as a formula: %s", what, text, tree)
				}
			}
			hit := searchHitOf(t, handler, "price", formula, cut)
			if !creating {
				requireSingleSnippetRead(t, "the snippet tree of the formula question", hit)
				return
			}
			if sources := mathCutTreeSources(t, hit.SnippetTree); !slices.Equal(sources, []string{"y"}) {
				t.Fatalf("the snippet tree of the formula question holds the formulas %q, want its document's y: %s", sources, hit.SnippetTree)
			}
		}
		t.Run("the present", func(t *testing.T) { requireSnippets(t, nil) })
		t.Run("at a cut", func(t *testing.T) {
			awaitBackgroundWrites(t, served)
			safeHorizon(t, served)
			cut := databaseCut(t, database)
			awaitBackgroundWrites(t, served)
			safeHorizon(t, served)
			fillTextVersionsPast(t, database, cut)
			requireSnippets(t, &cut)
		})
	})
}

// insertBlockAsk writes markdown, an ask block, at the end of the document artifactID as a
// session, and answers the id of the ask settlement indexes from it on issueKey.
func insertBlockAsk(t *testing.T, handler http.Handler, issueKey, artifactID, blockID, markdown, question string) string {
	t.Helper()
	if written := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"actor": sessionActor(),
		"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}},
	}); written.Code != http.StatusOK {
		t.Fatalf("write the ask block %s: status=%d body=%s", blockID, written.Code, written.Body.String())
	}
	awaitIndexedAskBlock(t, handler, artifactID, blockID, question)
	return blockAskID(t, handler, issueKey, blockID)
}

// On an ordinary build, a block ask hit whose texts main could have written - its document holds
// no formula and no stored rendering of its chosen label reads math - draws the one read of its
// snippet, byte for byte. A hit whose question and option a build that creates math wrote as
// formulas, answered with that option, draws the question's formula, the option's and the chosen
// label's from the rendering its answer stored, as the ask card draws them; and its flat label
// `1. First` reads on the line, as the one read reads it, and is no list.
func TestAnOrdinaryBuildDrawsABlockAsksSnippetAsItsAskDraws(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy, and captureLog
	// the default logger.
	handler, database := blockAskHandler(t)
	var formula, project string
	func() {
		defer pmdoc.CreateStagedForTest()()
		issue, ask := seedBlockAsk(t, handler, "Snippet formulas", "price",
			":::ask{#price urgency=\"med\"}\nPrice $y$ today?\n\n- Pick $z$\n- 1\\. First\n:::\n", "Price y today?")
		formula, project = ask, strings.SplitN(issue.Key, "-", 2)[0]
	}()
	answerSearchAsk(t, handler, formula, map[string]any{"selected": []string{"Pick z"}})
	plain := createReferenceAPIIssue(t, handler, project)
	mains := insertBlockAsk(t, handler, plain.Key, plain.PrimaryArtifactID, "plain",
		":::ask{#plain urgency=\"med\"}\nPlain quarterly?\n\n- Pay\n- Wait\n:::\n", "Plain quarterly?")
	answerSearchAsk(t, handler, mains, map[string]any{"selected": []string{"Pay"}, "text": "Use it"})

	requireSingleSnippetRead(t, "the snippet tree of main's block ask", searchHitOf(t, handler, "quarterly", mains, nil))

	tree := json.RawMessage(searchHitOf(t, handler, "price", formula, nil).SnippetTree)
	if sources := mathCutTreeSources(t, displaymodel.DisplayTree(tree)); !slices.Equal(sources, []string{"y", "z", "z"}) {
		t.Fatalf("the formula ask's snippet tree holds the formulas %q, want its question's y, its option's z and its chosen label's z: %s", sources, tree)
	}
	var root struct {
		Content []struct {
			Type string `json:"type"`
		} `json:"content"`
	}
	if err := json.Unmarshal(tree, &root); err != nil || len(root.Content) != 1 || root.Content[0].Type != "paragraph" {
		t.Fatalf("the formula ask's snippet tree is not one paragraph (%v): %s", err, tree)
	}
	if text := treeText(t, tree); text != "Price y today? Pick z 1. First  Pick z" {
		t.Fatalf("the formula ask's snippet tree reads %q: %s", text, tree)
	}

	// A stored rendering that does not match the answer's chosen slots is no source of the label:
	// the search answers, the label draws as its flat text, and a warning names the ask.
	logs := captureLog(t)
	if _, err := database.Pool.Exec(t.Context(), `update ask_chosen_label_sources
		set sources = '[{"label":"Other","markdown":"Pick $z$","math":true}]' where ask_id = $1::uuid`, formula); err != nil {
		t.Fatalf("store a rendering of another label: %v", err)
	}
	tree = json.RawMessage(searchHitOf(t, handler, "price", formula, nil).SnippetTree)
	if sources := mathCutTreeSources(t, displaymodel.DisplayTree(tree)); !slices.Equal(sources, []string{"y", "z"}) {
		t.Fatalf("with a rendering of another label the snippet tree holds the formulas %q, want the question's y and the option's z: %s", sources, tree)
	}
	if text := treeText(t, tree); text != "Price y today? Pick z 1. First  Pick z" {
		t.Fatalf("with a rendering of another label the snippet tree reads %q: %s", text, tree)
	}
	if !strings.Contains(logs.String(), "ask="+formula) {
		t.Fatalf("no warning names the ask %s:\n%s", formula, logs.String())
	}
}

// A route search's scan reads no tree for a block ask hit it keeps: the hit is drawn once, after
// its pieces are read (drawBlockAskSnippets). A scan that keeps none reads the tree itself.
func TestTheScanReadsNoTreeForABlockAskHitItKeeps(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	row := strings.Replace(strings.Replace(strings.Replace(searchRowShape,
		"'document'::text, 'issue'::text", "'ask'::text, 'issue'::text", 1),
		"1::int, $2::text, null::text[]", "1::int, null::text, null::text[]", 1),
		"null::integer, false, false", "null::integer, true, false", 1)
	if row == searchRowShape {
		t.Fatal("the row shape holds none of the columns this test changes")
	}
	scan := func(snippets *blockAskSnippets) displaymodel.SearchResult {
		t.Helper()
		rows, err := database.Pool.Query(context.Background(), row, markStart+"astrolabe"+markEnd+" sextant", "astrolabe sextant")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		response, err := scanSearchPage(rows, "astrolabe", 20, 0, true, snippets)
		if err != nil || len(response.Results) != 1 {
			t.Fatalf("scan the block ask row: %d results, %v", len(response.Results), err)
		}
		return response.Results[0]
	}
	if read := scan(nil); read.SnippetTree == nil {
		t.Fatal("a scan that keeps no hit read no tree")
	}
	snippets := newBlockAskSnippets(true)
	if kept := scan(snippets); kept.SnippetTree != nil || len(snippets.hits) != 1 {
		t.Fatalf("a scan that keeps the hit read the tree %s and kept %d hits, want no tree and one hit", kept.SnippetTree, len(snippets.hits))
	}
}
