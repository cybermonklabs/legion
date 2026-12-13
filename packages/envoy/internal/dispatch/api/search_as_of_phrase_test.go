// search_as_of_phrase_test.go holds the keyword table's match at a past time (text_matched,
// searchAsOfVersions) to the answer the full query gives over the versions at the cut, for a
// phrase, a negated word and a query with no indexable part, and holds what a phrase search's
// keyword legs read at a cut to the bound of what the same legs read at the present.
package api

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"text/tabwriter"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// phraseCase is one comment of a test of this file: its name in the test's messages, its id, and
// whether a search at the cut and a search at the present find it.
type phraseCase struct {
	name, id   string
	atCut, now bool
}

// requirePhraseHits fails t unless the keyword search of q, at cut where cut is not nil and at
// the present where it is, finds exactly the comments of cases that the search is meant to find,
// both as a search that narrows by nothing and as one narrowed to the author of every comment.
// The first ranks each post kind first only where q has a word to rank by, and reads each post
// kind whole where it has none; the second reads each post kind whole (ranksFirstAtACut).
func requirePhraseHits(t *testing.T, w *searchAtCutWorld, q string, cut *asof.Cut, cases []phraseCase) {
	t.Helper()
	whole := keywords(q)
	whole.Set("author", "alice")
	for _, form := range []struct {
		name  string
		query url.Values
	}{{"ranking first", keywords(q)}, {"reading whole", whole}} {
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

// TestAPhraseSearchAtACutFindsOnlyTheVersionsThenThatHoldThePhrase: a phrase search at a cut finds
// a comment whose version at the cut holds the phrase, and not a comment whose version at the cut
// holds the phrase's words apart. Nor does it find a comment by a version that held the phrase
// and that a later version replaced before the cut, a comment that took the phrase after the cut,
// or a comment written with it after the cut. The keyword table's match reads its index by the
// phrase's words alone (searchAsOfVersions), so every version that holds the words is a
// candidate, those at the cut that do not hold the phrase among them; only the full query, tested
// on the versions at the cut, leaves those out. The present finds the comments that hold the
// phrase now, so their absence at the cut is the cut's.
func TestAPhraseSearchAtACutFindsOnlyTheVersionsThenThatHoldThePhrase(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "PHRASEF", "Mend the harbour nets", "The net mender's list.")
	held := w.comment(t, "The copper lantern whistle hangs by the door.")
	apart := w.comment(t, "The whistle by the copper door and the lantern.")
	replaced := w.comment(t, "A copper lantern whistle in the shed.")
	w.edit(t, "/api/v1/comments/"+replaced, "A lantern in the shed, and a copper whistle by it.")
	later := w.comment(t, "The lantern and the copper whistle are in the loft.")
	cut := w.cut(t)
	awaitDatabasePast(t, w.database, cut.Time())
	w.edit(t, "/api/v1/comments/"+later, "The copper lantern whistle is in the loft.")
	added := w.comment(t, "Another copper lantern whistle arrives.")
	w.settle(t)

	const phrase = `"copper lantern whistle"`
	cases := []phraseCase{
		{"the comment that holds the phrase at the cut", held, true, true},
		{"the comment that holds the phrase's words apart at the cut", apart, false, false},
		{"the comment whose version holding the phrase was replaced before the cut", replaced, false, false},
		{"the comment that took the phrase after the cut", later, false, true},
		{"the comment written with the phrase after the cut", added, false, true},
	}
	requirePhraseHits(t, w, phrase, nil, cases)
	w.fill(t, cut)
	requirePhraseHits(t, w, phrase, &cut, cases)
}

// TestANegatedWordAtACutLeavesOutTheVersionsThenThatHoldIt: a search of a word and a negated word
// (`lantern -harbor`, which websearch_to_tsquery reads as 'lantern' & !'harbor', and querytree as
// 'lantern') finds at a cut a comment whose version at the cut holds the word alone, and not one
// whose version at the cut holds both words. A comment that took the negated word after the cut is
// found, and one that dropped it after the cut is not; the present answers both the other way,
// so the answer is the cut's. The keyword table's match reads its index by the query's words
// alone, which hold no negation, so the versions that hold the negated word are candidates too,
// and only the full query, tested on the versions at the cut, leaves them out.
func TestANegatedWordAtACutLeavesOutTheVersionsThenThatHoldIt(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "PHRASEN", "Mend the quay steps", "The mason's list.")
	both := w.comment(t, "The lantern by the harbor wall.")
	alone := w.comment(t, "The lantern on the hill.")
	gained := w.comment(t, "The lantern in the barn.")
	dropped := w.comment(t, "The lantern near the harbor.")
	cut := w.cut(t)
	awaitDatabasePast(t, w.database, cut.Time())
	w.edit(t, "/api/v1/comments/"+gained, "The lantern in the barn by the harbor.")
	w.edit(t, "/api/v1/comments/"+dropped, "The lantern near the barn.")
	w.settle(t)

	const query = "lantern -harbor"
	cases := []phraseCase{
		{"the comment that holds both words at the cut", both, false, false},
		{"the comment that holds the word alone at the cut", alone, true, true},
		{"the comment that took the negated word after the cut", gained, true, false},
		{"the comment that dropped the negated word after the cut", dropped, false, true},
	}
	requirePhraseHits(t, w, query, nil, cases)
	w.fill(t, cut)
	requirePhraseHits(t, w, query, &cut, cases)
}

// TestAQueryWithNoIndexablePartAtACutFindsTheVersionsThenWithoutTheWord: a search of a negated
// word alone (`-harbor`, which websearch_to_tsquery reads as !'harbor' and whose querytree is T,
// no part an index can answer) finds at a cut each comment whose version at the cut lacks the
// word and no comment whose version at the cut holds it, whatever an edit after the cut did. The
// keyword table's match reads such a query whole, as it reads every query whose querytree is T
// (searchAsOfVersions): T is no query of the words, and read as one it is the lexeme T, which no
// comment here holds, so a match by it would find none of them. The present answers the two
// comments edited after the cut the other way, so the answer is the cut's.
func TestAQueryWithNoIndexablePartAtACutFindsTheVersionsThenWithoutTheWord(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "PHRASET", "Mend the slipway", "The shipwright's list.")
	without := w.comment(t, "The quay at dawn.")
	with := w.comment(t, "The harbor at dusk.")
	lost := w.comment(t, "The harbor at noon.")
	gained := w.comment(t, "The dunes at noon.")
	cut := w.cut(t)
	awaitDatabasePast(t, w.database, cut.Time())
	w.edit(t, "/api/v1/comments/"+lost, "The quay at noon.")
	w.edit(t, "/api/v1/comments/"+gained, "The harbor dunes at noon.")
	w.settle(t)

	const query = "-harbor"
	cases := []phraseCase{
		{"the comment that lacks the word at the cut", without, true, true},
		{"the comment that holds the word at the cut", with, false, false},
		{"the comment that dropped the word after the cut", lost, false, true},
		{"the comment that took the word after the cut", gained, true, false},
	}
	requirePhraseHits(t, w, query, nil, cases)
	w.fill(t, cut)
	requirePhraseHits(t, w, query, &cut, cases)
}

// The corpus of TestAPhraseSearchAtACutReadsItsKeywordLegsWithinTheBoundOfThePresent.
//
//   - phraseBoundChaff comments each hold the phrase's three words apart in every version, in a
//     body of phraseBoundChars characters of random words, so each version's vector is stored out
//     of line, and phraseBoundNeedles more hold the phrase itself in every version. Every
//     phraseBoundReplacedEvery-th of them is edited once before the cut, so its first version is
//     replaced before the cut, and every one of them is edited phraseBoundEditsAfter times after
//     the cut.
//   - phraseBoundFiller comments of phraseBoundFillerChars characters of random words hold none of
//     the words. They are the keyword table's other versions: with them the table is read as a
//     table of production's size is, through its GIN index, and not by a scan of every row.
const (
	phraseBoundChaff         = 40
	phraseBoundNeedles       = 1
	phraseBoundChars         = 30000
	phraseBoundReplacedEvery = 4
	phraseBoundEditsAfter    = 3
	phraseBoundFiller        = 200
	phraseBoundFillerChars   = 1500
	// phraseBoundSeed seeds the random words, so every run writes the same corpus.
	phraseBoundSeed = 3786
)

// phraseBoundWords is the phrase's three words, each of more letters than a random word of
// phraseBoundText has, so no random word, nor its stem, is one of them.
var phraseBoundWords = [3]string{"copper", "lantern", "whistle"}

// phraseBoundHolds is what of the phrase a text of phraseBoundText holds: none of its words, its
// words apart, or the phrase itself.
type phraseBoundHolds int

const (
	phraseBoundNone phraseBoundHolds = iota
	phraseBoundApart
	phraseBoundTogether
)

// phraseBoundText is about chars characters of random words of four letters, in paragraphs, with
// what holds says of the phrase: its words apart, the first at the start, the second in the
// middle and the third near the end, or the phrase itself at the start.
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

// cutReadsBound is how many times the shared buffers the keyword legs of a phrase search read at
// the present the same legs may read at the cut, which
// TestAPhraseSearchAtACutReadsItsKeywordLegsWithinTheBoundOfThePresent holds them to.
const cutReadsBound = 1.5

// TestAPhraseSearchAtACutReadsItsKeywordLegsWithinTheBoundOfThePresent holds a phrase search's
// keyword legs at a cut, less the leg of the documents whose present version is after the cut, to
// reading at most cutReadsBound times the shared buffers the same search's keyword legs read at
// the present, counted as TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent counts an arm's.
//
// The keyword table holds every version of every item. Of the versions that hold the phrase's
// words (the corpus, phraseBoundChaff and the constants beside it), most started after the cut or
// were replaced before it, and every vector is stored out of line, as an issue's or a comment's on
// production is. A read of the table's GIN index cannot answer a phrase, so a match that tests the
// phrase there reads again the vector of every version that holds the words, of every time; the
// present tests it on the present rows alone. The keyword table's match reads the index by the
// words alone (searchAsOfVersions), which needs no vector, keeps the versions at the cut, and
// reads the vectors of those alone.
//
// It sends the phrase search, keywords only, through the server at the present and at the cut,
// and records the statement each run sent (the keyword statement at the present, searchAsOfQuery
// bound to the cut at the cut). At the cut it explains that statement; at the present, the
// weighted statement over the same keyword legs with the arguments the present search sent (a
// search of the present reads search_items by BM25 and runs no keyword legs). Each runs as
// EXPLAIN (ANALYZE, BUFFERS, VERBOSE, FORMAT JSON), once to warm the buffers and then several
// times to count them, and each keyword leg (phraseLegBlocks) is read, in the count whose plan
// read the fewest, for the shared buffers its subtree hit and read.
//
// It then explains the same two statements again as the request role, under the settings the
// request pool sends for an open viewer while no project is private (phraseRequestRoleScan), and
// holds those legs to the same bound (requirePhraseLegsAsTheRequestRole): production runs each
// statement as the request role, under the table's row security.
func TestAPhraseSearchAtACutReadsItsKeywordLegsWithinTheBoundOfThePresent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	statements := &statementCounter{}
	w := newSearchAtCutWorldWith(t, testServerOptions{tracer: statements}, "PHRASEB", "Survey the canal locks", "The lock keeper's log.")
	random := rand.New(rand.NewPCG(phraseBoundSeed, 1))
	for range phraseBoundFiller {
		w.comment(t, phraseBoundText(random, phraseBoundFillerChars, phraseBoundNone))
	}
	posts := make([]string, 0, phraseBoundChaff+phraseBoundNeedles)
	holds := map[string]phraseBoundHolds{}
	needles := map[string]bool{}
	for index := range phraseBoundChaff + phraseBoundNeedles {
		holding := phraseBoundApart
		if index >= phraseBoundChaff {
			holding = phraseBoundTogether
		}
		id := w.comment(t, phraseBoundText(random, phraseBoundChars, holding))
		if index%phraseBoundReplacedEvery == 0 {
			w.edit(t, "/api/v1/comments/"+id, phraseBoundText(random, phraseBoundChars, holding))
		}
		posts, holds[id], needles[id] = append(posts, id), holding, holding == phraseBoundTogether
	}
	cut := w.cut(t)
	awaitDatabasePast(t, w.database, cut.Time())
	for range phraseBoundEditsAfter {
		for _, id := range posts {
			w.edit(t, "/api/v1/comments/"+id, phraseBoundText(random, phraseBoundChars, holds[id]))
		}
	}
	w.fill(t, cut)
	if _, err := w.database.Pool.Exec(ctx, "vacuum analyze"); err != nil {
		t.Fatalf("vacuum the database: %v", err)
	}
	phraseBoundCorpus(t, w.database, cut)

	phrase := `"` + strings.Join(phraseBoundWords[:], " ") + `"`
	target := "/api/v1/search/results?" + keywords(phrase).Encode()
	atTheCut, err := asof.Bind(searchAsOfQuery(store.TextVersions{Cut: cut.Time()}, true, searchKinds(0)), cut)
	if err != nil {
		t.Fatalf("bind searchAsOfQuery to the cut: %v", err)
	}
	sent := phraseKeywordStatement(t, statements, w.handler, target, "", searchKinds(0).statements().keyword, needles)
	then := phraseKeywordStatement(t, statements, w.handler, withAsOf(t, target, cut), cut.String(), atTheCut, needles)
	// A search of the present ranks its keyword half by BM25 over search_items and runs no keyword
	// legs of its own. The legs the cut's are held to are the weighted
	// statement's at the present, which a search at a cut is built on (searchQueryBody over
	// searchKeywordLegsSQL), bound to the search's own arguments through the viewer,
	// before the bm25 read's.
	present := explaintest.Statement{
		SQL:  searchQOpener(9, false) + searchQueryBody(searchKeywordLegsSQL, searchFusedSQL, "", searchSeenParam),
		Args: sent.Args[:searchSeenParam+1],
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
		if leg != phraseLegDocumentAfter && leg != phraseLegBelow && (!nowFound || !cutFound) {
			t.Fatalf("the %s leg is in the present's plan: %t, and in the cut's: %t; want it in both", leg, nowFound, cutFound)
		}
		presentSum += now
		if leg != phraseLegDocumentAfter {
			cutSum += cutBlocks
		}
		fmt.Fprintf(writer, "%s\t%.0f\t%.0f\n", leg, now, cutBlocks)
	}
	ratio := cutSum / presentSum
	fmt.Fprintf(writer, "the legs, less the %s\t%.0f\t%.0f (%.2f times)\n", phraseLegDocumentAfter, presentSum, cutSum, ratio)
	_ = writer.Flush()
	t.Logf("shared buffers hit and read by each keyword leg of the search for %s, at the present and at the cut %s:\n%s", phrase, cut, table.String())
	t.Logf("text_matched at the cut:\n%s", phrasePlanSubtree(cutPlan, slices.IndexFunc(cutPlan.nodes, func(node explaintest.Node) bool {
		return node.SubplanName == "CTE text_matched"
	})))
	if presentSum == 0 {
		t.Fatalf("the keyword legs at the present read no block: the plan says nothing of their reads")
	}
	if ratio > cutReadsBound {
		t.Errorf("at the cut the keyword legs, less the %s, read %.2f times the legs at the present, over %v", phraseLegDocumentAfter, ratio, cutReadsBound)
	}
	requirePhraseLegsAsTheRequestRole(t, w.database, present, then, phrase, cut)
}

// phraseBoundCorpus logs what the keyword table holds of the phrase's words at cut, and fails t
// unless it is the corpus the bound is about: most of the versions that hold the words are not
// versions at the cut, and every one of them has its vector stored out of line.
func phraseBoundCorpus(t *testing.T, database *store.Store, cut asof.Cut) {
	t.Helper()
	var all, after, replaced, outOfLine, versions, pages int
	var size float64
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*),
		       count(*) filter (where v.started_at > $1),
		       count(*) filter (where v.started_at <= $1 and exists (
		         select from public.search_text_versions l
		          where l.kind = v.kind and l.id = v.id and l.event_seq > v.event_seq and l.started_at <= $1)),
		       count(*) filter (where pg_column_toast_chunk_id(v.search) is not null),
		       coalesce(avg(pg_column_size(v.search)), 0),
		       (select count(*) from public.search_text_versions),
		       (select relpages from pg_class where oid = 'public.search_text_versions'::regclass)
		  from public.search_text_versions v
		 where v.search @@ to_tsquery('english', $2)`,
		cut.Time(), strings.Join(phraseBoundWords[:], " & ")).Scan(&all, &after, &replaced, &outOfLine, &size, &versions, &pages); err != nil {
		t.Fatalf("read the keyword table's versions of the phrase's words: %v", err)
	}
	t.Logf("the keyword table holds %d versions in %d pages; %d of them hold the phrase's words: %d started after the cut, %d were replaced before it, %d are versions at the cut; %d have their vector stored out of line, of %.0f bytes on average",
		versions, pages, all, after, replaced, all-after-replaced, outOfLine, size)
	if all == 0 || 2*(after+replaced) <= all || outOfLine != all {
		t.Fatalf("the corpus is not the one the bound is about: want most of the versions that hold the words to be no version at the cut, and every one of them stored out of line")
	}
}

// phraseKeywordStatement is the one statement that the search of GET target sent whose text is
// want (searchStatementSent). It fails the test unless the search finds the needles (the comments
// of needles marked true) and nothing else of needles.
func phraseKeywordStatement(t *testing.T, statements *statementCounter, handler http.Handler, target, cut, want string, needles map[string]bool) explaintest.Statement {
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

// The names phraseLegBlocks gives the keyword legs, in the order the statements union them: a
// leg is its kind, but for the second issue arm, the issues the query names by key; at a cut, the
// document arm that reads artifact_versions, the leg of the documents whose present version is
// after the cut (searchAsOfDocumentLegs); and, at a cut, the rows of the posts below their kind's
// boundary, which carry no kind as a literal (searchAsOfBoundedTail).
const (
	phraseLegIssueNamed    = "issue named by key"
	phraseLegDocumentAfter = "document after the cut"
	phraseLegBelow         = "posts below their kind's boundary"
)

var phraseLegNames = []string{"issue", phraseLegIssueNamed, "document", phraseLegDocumentAfter, "comment", "ask", "message", phraseLegBelow}

// phraseLegBlocks runs statement as EXPLAIN (ANALYZE, BUFFERS, VERBOSE, FORMAT JSON) under the
// keyword scan's settings, once to warm the buffers and then countedRuns times to count them
// (explainSearchSamples), and answers, by the leg's name (phraseLegNames), the shared buffers each
// keyword leg hit and read in the counted run whose plan hit and read the fewest, and that run's
// plan (phraseLegBlocksUnder).
func phraseLegBlocks(t *testing.T, database *store.Store, statement explaintest.Statement) (map[string]float64, searchPlanTree) {
	t.Helper()
	return phraseLegBlocksUnder(t, database, statement, searchKeywordScan)
}

// phraseLegBlocksUnder is phraseLegBlocks under the settings of scan. A leg is a child of the
// first Append under the plan named `CTE legs`, with its whole subtree, as kindsArms takes a
// meaning statement's arms: the select of one arm, the visibility test Postgres pushes into it
// (searchSplitPlanOf), and, for the first arm to scan a CTE, that CTE's plan, which runs as the
// scan pulls its rows (explaintest's Node).
func phraseLegBlocksUnder(t *testing.T, database *store.Store, statement explaintest.Statement, scan []string) (map[string]float64, searchPlanTree) {
	t.Helper()
	// The legs are counted as the fewest of countedRuns counted runs after one warm-up, as
	// cutReadsArmBlocks counts a meaning statement's arms, and explainSearchSamples fails unless
	// every counted run has the same plan and the same rows at each node. One count alone is not
	// what the legs read while other databases on the server change their catalogs. The catalog
	// changes of every database go through the server's one queue of 4,096 messages, and a backend
	// that falls too far behind it takes a reset at its next read of the queue (SICleanupQueue,
	// sinvaladt.c; ReceiveSharedInvalidMessages, sinval.c). The reset builds again, at once, every
	// relcache entry the statement holds open (RelationCacheInvalidate, relcache.c), and EXPLAIN
	// counts those catalog reads in the node that read the queue: hundreds of blocks, at the cut in
	// text_matched's join filter and at the present in the comment leg. explainSearchSamples holds
	// the lock of every TOAST table through the counted runs, so a detoasted value no longer reads
	// the queue (LockRelationOid, lmgr.c), but a run still reads it wherever it opens a table by
	// its name (relation_openrv_extended, relation.c), as PostgreSQL does each time it parses an
	// SQL function whose body is stored as text. A reset costs only the run it lands in
	// (outbox/order_test.go, claimReads), so when at least one counted run avoids a reset, the
	// fewest of them is that run's count. Two runs that agree would not do: a reset costs the same
	// blocks in each run it lands in, so two runs it reached agree as well. Under eight sessions
	// that each committed 400 CREATE TABLEs and then 400 DROP TABLEs in a loop, a reset reached at
	// most 4 of 9 counted runs of the cut, and never all of them. That is what was seen, not a
	// probability: whether a run takes a reset depends on the state of the server's one queue and
	// of the other sessions' churn, which consecutive runs share, so the runs are not independent
	// trials, and no count of them bounds the chance that a reset reaches every one of countedRuns.
	const warmups, countedRuns = 1, 8
	plan, _ := explainSearchSamples(t, database, statement, scan, "analyze, buffers, verbose", "keyword statement", warmups, countedRuns)
	tree := newSearchPlanTree(t, plan)
	union := -1
	if cte := slices.IndexFunc(tree.nodes, func(node explaintest.Node) bool { return node.SubplanName == "CTE legs" }); cte >= 0 {
		for queue := []int{cte}; len(queue) > 0; queue = queue[1:] {
			if tree.nodes[queue[0]].Type == "Append" {
				union = queue[0]
				break
			}
			queue = append(queue, tree.children[queue[0]]...)
		}
	}
	if union < 0 {
		t.Fatalf("the keyword statement's plan holds no Append under CTE legs:\n%s", explaintest.Outline(t, plan))
	}
	legs := map[string]float64{}
	issues := 0
	for _, leg := range tree.children[union] {
		if tree.nodes[leg].SubplanName != "" {
			continue
		}
		subtree := explaintest.Subtree(tree.nodes, leg)
		name := phraseLegBelow
		for _, at := range subtree {
			if kind, _, ok := searchSplitLiterals(tree.nodes[at].Output); ok {
				name = kind
				break
			}
		}
		switch {
		case name == "issue":
			if issues++; issues == 2 {
				name = phraseLegIssueNamed
			}
		case name == "document" && slices.ContainsFunc(subtree, func(at int) bool { return tree.nodes[at].Relation == "artifact_versions" }):
			name = phraseLegDocumentAfter
		}
		if _, twice := legs[name]; twice {
			t.Fatalf("the keyword statement's plan holds the %s leg twice:\n%s", name, explaintest.Outline(t, plan))
		}
		legs[name] = tree.nodes[leg].SharedHitBlocks + tree.nodes[leg].SharedReadBlocks
	}
	return legs, tree
}

// phrasePlanSubtree is the subtree of tree's node at root, a node to a line, each indented under
// the node it is under, with the conditions it tests, the rows it answered, the rows its recheck
// removed and the shared buffers it and the nodes under it hit and read.
func phrasePlanSubtree(tree searchPlanTree, root int) string {
	if root < 0 {
		return "(no such node)"
	}
	depths := map[int]int{root: 0}
	var lines strings.Builder
	for _, at := range explaintest.Subtree(tree.nodes, root) {
		node := tree.nodes[at]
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

// phraseRequestRoleScan is the keyword scan's settings followed by the settings statement the
// request pool sends for an open viewer while no project is private (fastPathRequestRole): every
// project of the corpus is public, so this is the viewer every search of a deployment with no
// private project runs as, the role dispatch_app under each table's row security.
func phraseRequestRoleScan() []string {
	return append(slices.Clone(searchKeywordScan), fastPathRequestRole)
}

// requirePhraseLegsAsTheRequestRole explains the keyword statements present and then as the
// request role (phraseRequestRoleScan), logs each leg's blocks at the present and at the cut, and
// holds the legs at the cut, less the leg of the documents whose present version is after the cut,
// to cutReadsBound times the legs at the present, as the test holds them as the owner.
func requirePhraseLegsAsTheRequestRole(t *testing.T, database *store.Store, present, then explaintest.Statement, phrase string, cut asof.Cut) {
	t.Helper()
	presentLegs, _ := phraseLegBlocksUnder(t, database, present, phraseRequestRoleScan())
	cutLegs, cutPlan := phraseLegBlocksUnder(t, database, then, phraseRequestRoleScan())
	var presentSum, cutSum float64
	var table strings.Builder
	writer := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	fmt.Fprintln(writer, "leg\tpresent blocks\tcut blocks")
	for _, leg := range phraseLegNames {
		now, nowFound := presentLegs[leg]
		cutBlocks, cutFound := cutLegs[leg]
		if leg != phraseLegDocumentAfter && leg != phraseLegBelow && (!nowFound || !cutFound) {
			t.Fatalf("as the request role, the %s leg is in the present's plan: %t, and in the cut's: %t; want it in both", leg, nowFound, cutFound)
		}
		presentSum += now
		if leg != phraseLegDocumentAfter {
			cutSum += cutBlocks
		}
		fmt.Fprintf(writer, "%s\t%.0f\t%.0f\n", leg, now, cutBlocks)
	}
	ratio := cutSum / presentSum
	fmt.Fprintf(writer, "the legs, less the %s\t%.0f\t%.0f (%.2f times)\n", phraseLegDocumentAfter, presentSum, cutSum, ratio)
	_ = writer.Flush()
	t.Logf("as the request role with every project public, shared buffers hit and read by each keyword leg of the search for %s, at the present and at the cut %s:\n%s", phrase, cut, table.String())
	t.Logf("as the request role, text_matched at the cut:\n%s", phrasePlanSubtree(cutPlan, slices.IndexFunc(cutPlan.nodes, func(node explaintest.Node) bool {
		return node.SubplanName == "CTE text_matched"
	})))
	if presentSum == 0 {
		t.Fatalf("as the request role, the keyword legs at the present read no block: the plan says nothing of their reads")
	}
	if ratio > cutReadsBound {
		t.Errorf("as the request role, at the cut the keyword legs, less the %s, read %.2f times the legs at the present, over %v", phraseLegDocumentAfter, ratio, cutReadsBound)
	}
}
