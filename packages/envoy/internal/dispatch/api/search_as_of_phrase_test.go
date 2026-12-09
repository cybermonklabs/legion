// search_as_of_phrase_test.go holds the keyword table's match at a past time (text_matched,
// searchAsOfVersions) to the answer the full query gives over the versions at the cut, for a
// phrase, a negated word and a query with no indexable part, and holds what a phrase search's
// keyword legs read at a cut to the bound of what the same legs read at the present.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
// EXPLAIN (ANALYZE, BUFFERS, VERBOSE, FORMAT JSON), once to warm the buffers and once to count
// them, in a transaction that holds the locks of every TOAST table and its index from before the
// first run (phraseExplain), and each keyword leg (phraseLegBlocks) is read for the shared buffers
// its subtree hit and read.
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
	// searchKeywordLegsSQL), bound to the search's own arguments: the first searchSeenParam of what
	// the present search sent, before the bm25 read's.
	present := explaintest.Statement{
		SQL:  searchQOpener(9) + searchQueryBody(searchKeywordLegsSQL, searchFusedSQL, "", searchSeenParam),
		Args: sent.Args[:searchSeenParam],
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
		func(response model.SearchResponse) string {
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
// keyword scan's settings, twice (phraseExplain), and answers the shared buffers each keyword leg
// of the second run's plan hit and read, by the leg's name (phraseLegNames), and the plan. A leg
// is a child of the first Append under the plan named `CTE legs`, with its whole subtree, as
// kindsArms takes a meaning statement's arms: the select of one arm, the visibility test Postgres
// pushes into it (searchSplitPlanOf), and, for the first arm to scan a CTE, that CTE's plan, which
// runs as the scan pulls its rows (explaintest's Node).
func phraseLegBlocks(t *testing.T, database *store.Store, statement explaintest.Statement) (map[string]float64, searchPlanTree) {
	t.Helper()
	plan := phraseExplain(t, database, statement)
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

// phraseExplain runs statement as EXPLAIN (ANALYZE, BUFFERS, VERBOSE, FORMAT JSON) twice in one
// transaction of its own, under the keyword scan's settings with jit off, as explainSearch does,
// and answers the second run's plan: the first run warms the buffers and the second counts them.
// Before the first run the transaction takes the locks of every TOAST table and its index
// (phraseHoldToastLocks), which it holds until it ends, so the counted run takes no reset of the
// backend's caches.
func phraseExplain(t *testing.T, database *store.Store, statement explaintest.Statement) json.RawMessage {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction the keyword statement is explained in: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, setting := range append(searchScanSettings(searchKeywordScan, time.Minute), "set local jit = off") {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	phraseHoldToastLocks(t, tx)
	var raw []byte
	for range 2 {
		if err := tx.QueryRow(ctx, "explain (analyze, buffers, verbose, format json) "+statement.SQL, statement.Args...).Scan(&raw); err != nil {
			t.Fatalf("explain the keyword statement: %v", err)
		}
	}
	return explaintest.OnePlan(t, raw)
}

// phraseHoldToastLocks takes AccessShareLock on every TOAST table of the database's own tables and
// on its index, in tx, until tx ends, and fails t unless pg_locks shows the backend holds each.
//
// A count of the keyword legs must not take a reset of the backend's caches. Each value a leg
// detoasts opens its TOAST table and that table's index, and closes both with AccessShareLock,
// which gives the locks back (toast_fetch_datum, detoast.c; heap_fetch_toast_slice, heaptoast.c),
// so the next value takes both locks again. Each lock that the transaction does not already hold
// calls AcceptInvalidationMessages (LockRelationOid, lmgr.c), and every other lock the counted run
// takes the warm-up run took in the same transaction. The catalog changes of every database on
// the server go through one queue of 4,096 messages, and a backend that falls too far behind it
// takes a reset (SICleanupQueue, sinvaladt.c; ReceiveSharedInvalidMessages, sinval.c). The reset
// builds again, at once, every relcache entry the statement holds open (RelationCacheInvalidate,
// relcache.c), and EXPLAIN counts those catalog reads in the node that was detoasting. While the
// tests of other databases change their catalogs, one reset in the counted run adds hundreds of
// blocks to the leg it lands in: at the cut, text_matched's join filter, whose detoasts come first;
// at the present, the comment leg. A reset costs only the run it lands in (outbox/order_test.go,
// claimReads), and the fewest of several counted runs takes a run it missed
// (search_as_of_reads_test.go, cutReadsArmBlocks); with both locks held from before the warm-up
// run, the counted run calls AcceptInvalidationMessages for no detoast, so no reset lands in it.
//
// It locks the TOAST table of every table, not of the tables the legs read alone, so a leg that
// reads another table needs no change here. A read of a table takes the table's lock, and its plan
// opens each index of the table with the same lock whatever path it takes (get_relation_info,
// plancat.c); both stay held until tx ends, and pg_locks then confirms both.
func phraseHoldToastLocks(t *testing.T, tx pgx.Tx) {
	t.Helper()
	ctx := t.Context()
	rows, err := tx.Query(ctx, `
		select c.reltoastrelid::regclass::text, c.reltoastrelid, i.indexrelid
		  from pg_class c
		  join pg_index i on i.indrelid = c.reltoastrelid
		 where c.reltoastrelid <> 0
		   and c.relnamespace not in ('pg_catalog'::regnamespace, 'information_schema'::regnamespace)
		 order by c.reltoastrelid, i.indexrelid`)
	if err != nil {
		t.Fatalf("list the TOAST tables to lock: %v", err)
	}
	var reads []string
	var locked []uint32
	for rows.Next() {
		var name string
		var toast, index uint32
		if err := rows.Scan(&name, &toast, &index); err != nil {
			t.Fatalf("read a TOAST table to lock: %v", err)
		}
		reads = append(reads, "select from "+name+" where chunk_id = 0 and chunk_seq = 0")
		locked = append(locked, toast, index)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list the TOAST tables to lock: %v", err)
	}
	if len(reads) == 0 {
		t.Fatalf("the database holds no TOAST table of its own tables: there is nothing to lock, and no vector the legs detoast is stored out of line")
	}
	if _, err := tx.Exec(ctx, "select count(*) from ("+strings.Join(reads, " union all ")+") toast"); err != nil {
		t.Fatalf("lock the TOAST tables and their indexes: %v", err)
	}
	var missing string
	if err := tx.QueryRow(ctx, `
		select coalesce(string_agg(r.oid::regclass::text, ', ' order by r.oid), '')
		  from unnest($1::oid[]) r (oid)
		 where not exists (
		   select from pg_locks l
		    where l.locktype = 'relation' and l.relation = r.oid and l.pid = pg_backend_pid()
		      and l.mode = 'AccessShareLock' and l.granted)`, locked).Scan(&missing); err != nil {
		t.Fatalf("read the locks the transaction holds: %v", err)
	}
	if missing != "" {
		t.Fatalf("the transaction the keyword statement is explained in holds no AccessShareLock on %s, so a detoast in its counted run can take a reset of the backend's caches and count the catalog reads that follow", missing)
	}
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
