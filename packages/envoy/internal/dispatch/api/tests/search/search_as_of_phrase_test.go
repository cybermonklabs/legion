//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"text/tabwriter"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/searchcorpus"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type phraseCase struct {
	name, id   string
	atCut, now bool
}

func requirePhraseHits(t *testing.T, w *searchAtCutWorld, q string, cut *asof.Cut, cases []phraseCase) {
	t.Helper()
	whole := apitest.Keywords(q)
	whole.Set("author", "alice")
	for _, form := range []struct {
		name  string
		query url.Values
	}{{"ranking first", apitest.Keywords(q)}, {"reading whole", whole}} {
		var answer searchAnswer
		when := "the present"
		if cut != nil {
			answer, when = w.searchAt(t, form.query, *cut), "the cut"
		} else {
			answer = searchAnswer{SearchResponse: w.searchNow(t, form.query)}
		}
		for _, item := range cases {
			want := item.now
			if cut != nil {
				want = item.atCut
			}
			if found := answer.hit("comment", item.id) != nil; found != want {
				t.Errorf("the search %s for %s at %s finds %s (comment %s): %t, want %t", form.name, q, when, item.name, item.id, found, want)
			}
		}
	}
}

func TestAPhraseSearchAtACutFindsOnlyTheVersionsThenThatHoldThePhrase(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "PHRASEF", "Mend the harbour nets", "The net mender's list.")
	held := w.Comment(t, "The copper lantern whistle hangs by the door.")
	apart := w.Comment(t, "The whistle by the copper door and the lantern.")
	replaced := w.Comment(t, "A copper lantern whistle in the shed.")
	w.Edit(t, "/api/v1/comments/"+replaced, "A lantern in the shed, and a copper whistle by it.")
	later := w.Comment(t, "The lantern and the copper whistle are in the loft.")
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time())
	w.Edit(t, "/api/v1/comments/"+later, "The copper lantern whistle is in the loft.")
	added := w.Comment(t, "Another copper lantern whistle arrives.")
	w.Settle(t)

	const phrase = `"copper lantern whistle"`
	cases := []phraseCase{
		{"the comment that holds the phrase at the cut", held, true, true},
		{"the comment that holds the phrase's words apart at the cut", apart, false, false},
		{"the comment whose version holding the phrase was replaced before the cut", replaced, false, false},
		{"the comment that took the phrase after the cut", later, false, true},
		{"the comment written with the phrase after the cut", added, false, true},
	}
	requirePhraseHits(t, w, phrase, nil, cases)
	w.Fill(t, cut)
	requirePhraseHits(t, w, phrase, &cut, cases)
}

func TestANegatedWordAtACutLeavesOutTheVersionsThenThatHoldIt(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "PHRASEN", "Mend the quay steps", "The mason's list.")
	both := w.Comment(t, "The lantern by the harbor wall.")
	alone := w.Comment(t, "The lantern on the hill.")
	gained := w.Comment(t, "The lantern in the barn.")
	dropped := w.Comment(t, "The lantern near the harbor.")
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time())
	w.Edit(t, "/api/v1/comments/"+gained, "The lantern in the barn by the harbor.")
	w.Edit(t, "/api/v1/comments/"+dropped, "The lantern near the barn.")
	w.Settle(t)

	const query = "lantern -harbor"
	cases := []phraseCase{
		{"the comment that holds both words at the cut", both, false, false},
		{"the comment that holds the word alone at the cut", alone, true, true},
		{"the comment that took the negated word after the cut", gained, true, false},
		{"the comment that dropped the negated word after the cut", dropped, false, true},
	}
	requirePhraseHits(t, w, query, nil, cases)
	w.Fill(t, cut)
	requirePhraseHits(t, w, query, &cut, cases)
}

func TestAQueryWithNoIndexablePartAtACutFindsTheVersionsThenWithoutTheWord(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "PHRASET", "Mend the slipway", "The shipwright's list.")
	without := w.Comment(t, "The quay at dawn.")
	with := w.Comment(t, "The harbor at dusk.")
	lost := w.Comment(t, "The harbor at noon.")
	gained := w.Comment(t, "The dunes at noon.")
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time())
	w.Edit(t, "/api/v1/comments/"+lost, "The quay at noon.")
	w.Edit(t, "/api/v1/comments/"+gained, "The harbor dunes at noon.")
	w.Settle(t)

	const query = "-harbor"
	cases := []phraseCase{
		{"the comment that lacks the word at the cut", without, true, true},
		{"the comment that holds the word at the cut", with, false, false},
		{"the comment that dropped the word after the cut", lost, false, true},
		{"the comment that took the word after the cut", gained, true, false},
	}
	requirePhraseHits(t, w, query, nil, cases)
	w.Fill(t, cut)
	requirePhraseHits(t, w, query, &cut, cases)
}

const cutReadsBound = 1.5

// phraseFilled is the full phrase corpus's template (searchcorpus.PhraseFilled). Bazel restores
// it from //bazel/postgres:search_corpus_snapshot. Plain go test fills it on demand.
// The race copy writes a smaller corpus through its own test server, on the real clock.
func phraseFilled(t *testing.T) storetest.Filled {
	return searchcorpus.PhraseFilled(phraseServer(t), searchcorpus.WaitClock{})
}

// phraseServer starts this package's test server on a corpus's store for the corpus's writes.
func phraseServer(t *testing.T) searchcorpus.Server {
	return func(_ context.Context, database *store.Store) (searchcorpus.API, error) {
		handler, _, _, stop := testserver.NewStoppableTestServer(t, testserver.TestServerOptions{Store: database, Embedder: &apitest.FakeEmbedder{}})
		return stoppableAPI{Handler: handler, stop: stop}, nil
	}
}

// stoppableAPI is a testserver.NewStoppableTestServer as a searchcorpus.API. Its stop fails the test
// itself where the server's shutdown fails.
type stoppableAPI struct {
	http.Handler
	stop func()
}

func (s stoppableAPI) Stop() error {
	s.stop()
	return nil
}

// If this test fails because it is brittle, delete it.
func TestAPhraseSearchAtACutReadsItsKeywordLegsWithinTheBoundOfThePresent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.OpenFilled(t, phraseFilled(t))
	if err := searchcorpus.FromArchive(ctx, database); err != nil {
		t.Fatalf("the original census must name the archive: %v", err)
	}
	const controlSource = "non_archive_census_control"
	var source string
	err := database.Pool.QueryRow(ctx, "update "+searchcorpus.CensusTable+" set source_database = $1 returning source_database::text", controlSource).Scan(&source)
	if err != nil || source != controlSource {
		t.Fatalf("change the copied archive census: source %q, error %v", source, err)
	}
	if os.Getenv("TEST_SRCDIR") != "" || os.Getenv("DISPATCH_TEST_BAZEL_FILLED") == "1" {
		if err := searchcorpus.FromArchive(ctx, database); err != nil {
			t.Fatal(err)
		}
	}
	corpus, err := searchcorpus.ReadPhrase(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	if err := corpus.CheckNeedles(searchcorpus.PhraseFull); err != nil {
		t.Fatal(err)
	}
	if err := corpus.CheckDigest(ctx, database); err != nil {
		t.Fatal(err)
	}
	if err := searchcorpus.CheckRestored(ctx, database, corpus.Relations); err != nil {
		t.Fatalf("the phrase corpus's copy is not the corpus its write settled: %v", err)
	}
	cut, err := corpus.CutAt()
	if err != nil {
		t.Fatal(err)
	}
	census, err := searchcorpus.CheckPhrase(ctx, database, cut, searchcorpus.PhraseFull)
	if err != nil {
		t.Fatal(err)
	}
	t.Log(census)
	if census != corpus.Census {
		t.Fatalf("the phrase corpus's copy reads otherwise than its write: %s; the write read %s", census, corpus.Census)
	}
	statements := &apitest.StatementCounter{}
	w := searchAtCutWorldOn(t, testserver.TestServerOptions{Tracer: statements, Store: database}, corpus.Issue, corpus.Spec)

	phrase := `"` + strings.Join(searchcorpus.PhraseWords[:], " ") + `"`
	target := "/api/v1/search/results?" + apitest.Keywords(phrase).Encode()
	atTheCut, err := asof.Bind(core.SearchAsOfQueryForTest(store.TextVersions{Cut: cut.Time()}, true, core.SearchKindsForTest(0)), cut)
	if err != nil {
		t.Fatalf("bind searchAsOfQuery to the cut: %v", err)
	}
	sent := phraseKeywordStatement(t, statements, w.handler, target, "", core.SearchStatementsKeywordForTest(core.SearchKindsStatementsForTest(core.SearchKindsForTest(0))), corpus.Needles)
	then := phraseKeywordStatement(t, statements, w.handler, testserver.WithAsOf(t, target, cut), cut.String(), atTheCut, corpus.Needles)
	present := explaintest.Statement{
		SQL:  core.SearchQOpenerForTest(9, false) + core.SearchQueryBodyForTest(testserver.SearchKeywordLegsSQL, core.SearchFusedSQLForTest, "", core.SearchSeenParamForTest),
		Args: sent.Args[:core.SearchSeenParamForTest+3],
	}

	presentLegs, _ := phraseLegBlocks(t, w.database, present)
	cutLegs, cutPlan := phraseLegBlocks(t, w.database, then)
	var presentSum, cutSum float64
	var table strings.Builder
	writer := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	fmt.Fprintln(writer, "leg\tpresent blocks\tcut blocks")
	for _, leg := range phraseLegNames {
		now, nowFound := presentLegs[leg]
		cutBlocks, cutFound := cutLegs[leg]
		if leg != phraseLegDocumentAfter && leg != phraseLegStatusComment && leg != phraseLegBelow && (!nowFound || !cutFound) {
			t.Fatalf("the %s leg is in the present's plan: %t, and in the cut's: %t; want it in both", leg, nowFound, cutFound)
		}
		presentSum += now
		if leg == phraseLegDocumentAfter {
			cutSum -= cutBlocks
		} else {
			cutSum += cutBlocks
		}
		fmt.Fprintf(writer, "%s\t%.0f\t%.0f\n", leg, now, cutBlocks)
	}
	ratio := cutSum / presentSum
	fmt.Fprintf(writer, "the legs, less the %s\t%.0f\t%.0f (%.2f times)\n", phraseLegDocumentAfter, presentSum, cutSum, ratio)
	_ = writer.Flush()
	t.Logf("shared buffers hit and read by each keyword leg of the search for %s, at the present and at the cut %s:\n%s", phrase, cut, table.String())
	t.Logf("text_matched at the cut:\n%s", phrasePlanSubtree(cutPlan, slices.IndexFunc(cutPlan.Nodes, func(node explaintest.Node) bool {
		return node.SubplanName == "CTE text_matched"
	})))
	if presentSum == 0 {
		t.Fatalf("the keyword legs at the present read no block: the plan says nothing of their reads")
	}
	if ratio > cutReadsBound {
		t.Errorf("at the cut the keyword legs, less the %s, read %.2f times the legs at the present, over %v", phraseLegDocumentAfter, ratio, cutReadsBound)
	}
}

func phraseKeywordStatement(t *testing.T, statements *apitest.StatementCounter, handler http.Handler, target, cut, want string, needles map[string]bool) explaintest.Statement {
	t.Helper()
	return searchStatementSent(t, statements, handler, target, cut, "statements of the text the read path picks",
		func(sql string) bool { return sql == want },
		func(response displaymodel.SearchResponse) string {
			answer := searchAnswer{SearchResponse: response}
			for id, needle := range needles {
				if found := answer.hit("comment", id) != nil; found != needle {
					return fmt.Sprintf("finds the comment %s: %t, want %t", id, found, needle)
				}
			}
			return ""
		})
}

const (
	phraseLegIssueNamed    = "issue named by key"
	phraseLegDocumentAfter = "document after the cut"
	phraseLegStatusComment = "status comment"
	phraseLegBelow         = "posts below their kind's boundary"
)

var phraseLegNames = []string{"issue", phraseLegIssueNamed, "document", phraseLegDocumentAfter, "comment", phraseLegStatusComment, "ask", "message", phraseLegBelow}

func phraseLegBlocks(t *testing.T, database *store.Store, statement explaintest.Statement) (map[string]float64, apitest.SearchPlanTree) {
	t.Helper()
	const warmups, countedRuns = 1, 8
	plan, _ := explainSearchSamples(t, database, statement, (*core.SearchKeywordScanForTest), "analyze, buffers", "keyword statement", warmups, countedRuns)
	tree := apitest.NewSearchPlanTree(t, plan)
	union := -1
	if cte := slices.IndexFunc(tree.Nodes, func(node explaintest.Node) bool { return node.SubplanName == "CTE legs" }); cte >= 0 {
		for queue := []int{cte}; len(queue) > 0; queue = queue[1:] {
			if tree.Nodes[queue[0]].Type == "Append" {
				union = queue[0]
				break
			}
			queue = append(queue, tree.Children[queue[0]]...)
		}
	}
	if union < 0 {
		t.Fatalf("the keyword statement's plan holds no Append under CTE legs:\n%s", explaintest.Outline(t, plan))
	}
	legs := map[string]float64{}
	for _, leg := range tree.Children[union] {
		if tree.Nodes[leg].SubplanName != "" {
			continue
		}
		name := phraseLegName(tree.Nodes, leg)
		if name == "" {
			t.Fatalf("the keyword statement's plan has an unrecognized leg:\n%s", phrasePlanSubtree(tree, leg))
		}
		if _, twice := legs[name]; twice && name != "comment" {
			t.Fatalf("the keyword statement's plan holds the %s leg twice:\n%s", name, explaintest.Outline(t, plan))
		}
		legs[name] += tree.Nodes[leg].SharedHitBlocks + tree.Nodes[leg].SharedReadBlocks
	}
	matched := slices.IndexFunc(tree.Nodes, func(node explaintest.Node) bool { return node.SubplanName == "CTE document_matched" })
	if matched < 0 {
		return legs, tree
	}
	for _, arm := range tree.Children[matched] {
		if phraseLegName(tree.Nodes, arm) == phraseLegDocumentAfter {
			legs[phraseLegDocumentAfter] += tree.Nodes[arm].SharedHitBlocks + tree.Nodes[arm].SharedReadBlocks
		}
	}
	return legs, tree
}

func phraseLegName(nodes []explaintest.Node, leg int) string {
	var name string
	var afterCut, statusComment, standing, issues bool
	for _, at := range explaintest.Subtree(nodes, leg) {
		node := nodes[at]
		if node.FunctionName == "string_to_table" {
			statusComment = true
		}
		if node.Subplan != nodes[leg].Subplan {
			continue
		}
		alias, _, _ := strings.Cut(node.Alias, "_")
		switch {
		case node.FunctionName == "unnest" && alias == "named":
			return phraseLegIssueNamed
		case node.CTE == "document_matched":
			return "document"
		case node.CTE == "text_standing":
			standing = true
		case node.CTE == "text_issues":
			issues = true
		case node.CTE == "text_posts":
			switch alias {
			case "c":
				return "comment"
			case "k":
				return "ask"
			case "m":
				return "message"
			}
		case node.Relation == "document_search":
			name = "document"
		case node.Relation == "artifact_versions" || node.CTE == "artifact_versions":
			afterCut = true
		case node.Relation == "comments":
			name = "comment"
		case node.Relation == "asks":
			name = "ask"
		case node.Relation == "messages":
			name = "message"
		case name == "" && (node.Relation == "issues" || node.CTE == "issues"):
			name = "issue"
		}
	}
	if standing && issues {
		return "issue"
	}
	if standing {
		return phraseLegBelow
	}
	if name == "document" && afterCut {
		return phraseLegDocumentAfter
	}
	if name == "comment" && statusComment {
		return phraseLegStatusComment
	}
	return name
}

func phrasePlanSubtree(tree apitest.SearchPlanTree, root int) string {
	if root < 0 {
		return "(no such node)"
	}
	depths := map[int]int{root: 0}
	var lines strings.Builder
	for _, at := range explaintest.Subtree(tree.Nodes, root) {
		node := tree.Nodes[at]
		if at != root {
			depths[at] = depths[node.Parent] + 1
		}
		fmt.Fprintf(&lines, "%s%s", strings.Repeat("  ", depths[at]), node)
		if node.Alias != "" {
			fmt.Fprintf(&lines, " %s", node.Alias)
		}
		for _, condition := range [][2]string{{"Index Cond", node.IndexCond}, {"Recheck Cond", node.RecheckCond}, {"Filter", node.Filter}, {"Join Filter", node.JoinFilter}} {
			if condition[1] != "" {
				fmt.Fprintf(&lines, " [%s: %s]", condition[0], condition[1])
			}
		}
		fmt.Fprintf(&lines, " rows %.0f, loops %.0f, removed by index recheck %.0f, blocks %.0f\n",
			node.Rows, node.Loops, node.RowsRemovedByIndexRecheck, node.SharedHitBlocks+node.SharedReadBlocks)
	}
	return lines.String()
}
