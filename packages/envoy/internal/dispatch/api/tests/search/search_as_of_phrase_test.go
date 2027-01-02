//go:build testhooks

package search_test

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"text/tabwriter"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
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

const (
	phraseBoundChaff         = 20
	phraseBoundNeedles       = 2
	phraseBoundChars         = 30000
	phraseBoundReplacedEvery = 4
	phraseBoundEditsAfter    = 2
	phraseBoundFiller        = 100
	phraseBoundFillerChars   = 700
	phraseBoundTablePages    = 20
	phraseBoundSeed          = 3786
)

var phraseBoundWords = [3]string{"copper", "lantern", "whistle"}

type phraseBoundHolds int

const (
	phraseBoundNone phraseBoundHolds = iota
	phraseBoundApart
	phraseBoundTogether
)

func phraseBoundText(random *rand.Rand, chars int, holds phraseBoundHolds) string {
	words := make([]string, 0, chars/5+len(phraseBoundWords))
	for range chars / 5 {
		word := make([]byte, 4)
		for index := range word {
			word[index] = byte('a' + random.IntN(26))
		}
		words = append(words, string(word))
	}
	switch holds {
	case phraseBoundApart:
		words[1], words[len(words)/2], words[len(words)-2] = phraseBoundWords[0], phraseBoundWords[1], phraseBoundWords[2]
	case phraseBoundTogether:
		words = slices.Insert(words, 1, phraseBoundWords[:]...)
	}
	var text strings.Builder
	for index, word := range words {
		switch {
		case index == 0:
		case index%400 == 0:
			text.WriteString("\n\n")
		default:
			text.WriteByte(' ')
		}
		text.WriteString(word)
	}
	return text.String()
}

const cutReadsBound = 1.5

// If this test fails because it is brittle, delete it.
func TestAPhraseSearchAtACutReadsItsKeywordLegsWithinTheBoundOfThePresent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	statements := &apitest.StatementCounter{}
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: statements}, "PHRASEB", "Survey the canal locks", "The lock keeper's log.")
	random := rand.New(rand.NewPCG(phraseBoundSeed, 1))
	for range phraseBoundFiller {
		w.Comment(t, phraseBoundText(random, phraseBoundFillerChars, phraseBoundNone))
	}
	posts := make([]string, 0, phraseBoundChaff+phraseBoundNeedles)
	holds := map[string]phraseBoundHolds{}
	needles := map[string]bool{}
	edits := map[string]string{}
	for index := range phraseBoundChaff + phraseBoundNeedles {
		holding := phraseBoundApart
		if index >= phraseBoundChaff {
			holding = phraseBoundTogether
		}
		var id string
		if index%2 == 1 {
			id = w.MovedPost(t, phraseBoundText(random, phraseBoundChars, holding))
			edits[id] = "/api/v1/messages/" + id
		} else {
			id = w.Comment(t, phraseBoundText(random, phraseBoundChars, holding))
			edits[id] = "/api/v1/comments/" + id
		}
		if (index/2)%phraseBoundReplacedEvery == 0 {
			w.Edit(t, edits[id], phraseBoundText(random, phraseBoundChars, holding))
		}
		posts, holds[id], needles[id] = append(posts, id), holding, holding == phraseBoundTogether
	}
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time())
	for range phraseBoundEditsAfter {
		for _, id := range posts {
			w.Edit(t, edits[id], phraseBoundText(random, phraseBoundChars, holds[id]))
		}
	}
	w.Fill(t, cut)
	if err := testdb.ExecSetupMaintenance(ctx, w.database.Pool, "vacuum analyze"); err != nil {
		t.Fatalf("vacuum the database: %v", err)
	}
	settleKeywordTable(t, w.database)
	phraseBoundCorpus(t, w.database, cut)

	phrase := `"` + strings.Join(phraseBoundWords[:], " ") + `"`
	target := "/api/v1/search/results?" + apitest.Keywords(phrase).Encode()
	atTheCut, err := asof.Bind(searchkit.SearchAsOfQueryForTest(store.TextVersions{Cut: cut.Time()}, true, searchkit.SearchKinds(0)), cut)
	if err != nil {
		t.Fatalf("bind searchAsOfQuery to the cut: %v", err)
	}
	sent := phraseKeywordStatement(t, statements, w.handler, target, "", searchkit.SearchStatementsKeywordForTest(searchkit.SearchKindsStatementsForTest(searchkit.SearchKinds(0))), needles)
	then := phraseKeywordStatement(t, statements, w.handler, testserver.WithAsOf(t, target, cut), cut.String(), atTheCut, needles)
	present := explaintest.Statement{
		SQL:  searchkit.SearchQOpenerForTest(9, false) + searchkit.SearchQueryBodyForTest(testserver.SearchKeywordLegsSQL, searchkit.SearchFusedSQLForTest, "", searchkit.SearchSeenParamForTest),
		Args: sent.Args[:searchkit.SearchSeenParamForTest+3],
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

func phraseBoundCorpus(t *testing.T, database *store.Store, cut asof.Cut) {
	t.Helper()
	var all, after, replaced, outOfLine, moved, versions, pages int
	var size float64
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*),
		       count(*) filter (where v.started_at > $1),
		       count(*) filter (where v.started_at <= $1 and exists (
		         select from public.search_text_versions l
		          where l.kind = v.kind and l.id = v.id and l.event_seq > v.event_seq and l.started_at <= $1)),
		       count(*) filter (where pg_column_toast_chunk_id(v.search) is not null),
		       count(*) filter (where v.kind = 'comment' and exists (
		         select from public.comments c where c.moved and c.id = `+store.CanonicalUUID("v.id")+`)),
		       coalesce(avg(pg_column_size(v.search)), 0),
		       (select count(*) from public.search_text_versions),
		       (select relpages from pg_class where oid = 'public.search_text_versions'::regclass)
		  from public.search_text_versions v
		 where v.search @@ to_tsquery('english', $2)`,
		cut.Time(), strings.Join(phraseBoundWords[:], " & ")).Scan(&all, &after, &replaced, &outOfLine, &moved, &size, &versions, &pages); err != nil {
		t.Fatalf("read the keyword table's versions of the phrase's words: %v", err)
	}
	t.Logf("the keyword table holds %d versions in %d pages; %d of them hold the phrase's words: %d started after the cut, %d were replaced before it, %d are versions at the cut, %d are moved posts'; %d have their vector stored out of line, of %.0f bytes on average",
		versions, pages, all, after, replaced, all-after-replaced, moved, outOfLine, size)
	if all == 0 || 2*(after+replaced) <= all || outOfLine != all {
		t.Fatalf("the corpus is not the one the bound is about: want most of the versions that hold the words to be no version at the cut, and every one of them stored out of line")
	}
	if pages < phraseBoundTablePages {
		t.Fatalf("the keyword table has %d pages, want at least %d: PostgreSQL reads a smaller one whole, with each vector stored out of line, whose reads its estimate leaves out", pages, phraseBoundTablePages)
	}
	if 4*moved < all {
		t.Fatalf("%d of the %d versions that hold the words are moved posts', want about half: the comment leg's bound is about moved posts too", moved, all)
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

var phraseLegNames = []string{"issue", phraseLegIssueNamed, "document", phraseLegDocumentAfter, "comment", phraseLegStatusComment, "ask", phraseLegBelow}

func phraseLegBlocks(t *testing.T, database *store.Store, statement explaintest.Statement) (map[string]float64, apitest.SearchPlanTree) {
	t.Helper()
	const warmups, countedRuns = 1, 2
	plan, _ := explainSearchSamples(t, database, statement, (*searchkit.SearchKeywordScanForTest), "analyze, buffers", "keyword statement", warmups, countedRuns)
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
			}
		case node.Relation == "document_search":
			name = "document"
		case node.Relation == "artifact_versions" || node.CTE == "artifact_versions":
			afterCut = true
		case node.Relation == "comments":
			name = "comment"
		case node.Relation == "asks":
			name = "ask"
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
