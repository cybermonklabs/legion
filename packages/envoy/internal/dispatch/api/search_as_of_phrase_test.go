package api

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"text/tabwriter"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

const (
	phraseBoundChaff         = 40
	phraseBoundNeedles       = 2
	phraseBoundChars         = 30000
	phraseBoundReplacedEvery = 4
	phraseBoundEditsAfter    = 3
	phraseBoundFiller        = 200
	phraseBoundFillerChars   = 1500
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

// phraseBoundWriters is how many of the corpus's writes are sent at once: the test store's pool
// holds four connections (storetest), and each write holds one for its transaction. A write holds
// its issue's owner lock until it commits (owner_lock), so the posts are spread over as many
// issues of the project, each post on the issue of its index, so that writes sent together seldom
// wait for one another.
const phraseBoundWriters = 4

// If this test fails because it is brittle, delete it.
func TestAPhraseSearchAtACutReadsItsKeywordLegsWithinTheBoundOfThePresent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	statements := &statementCounter{}
	w := newSearchAtCutWorldWith(t, testServerOptions{tracer: statements}, "PHRASEB", "Survey the canal locks", "The lock keeper's log.")
	// Every text is drawn before the first write, in the order the writes were once sent one by
	// one, so the corpus holds the same texts in every run; the writes of one phase then go at
	// once, each post's in its order.
	random := rand.New(rand.NewPCG(phraseBoundSeed, 1))
	drawn, texts := sha256.New(), 0
	draw := func(chars int, holds phraseBoundHolds) string {
		text := phraseBoundText(random, chars, holds)
		_, _ = drawn.Write([]byte(text))
		texts++
		return text
	}
	filler := make([]string, phraseBoundFiller)
	for index := range filler {
		filler[index] = draw(phraseBoundFillerChars, phraseBoundNone)
	}
	holdings := make([]phraseBoundHolds, phraseBoundChaff+phraseBoundNeedles)
	before := make([][]string, len(holdings))
	for index := range holdings {
		holdings[index] = phraseBoundApart
		if index >= phraseBoundChaff {
			holdings[index] = phraseBoundTogether
		}
		before[index] = []string{draw(phraseBoundChars, holdings[index])}
		if (index/2)%phraseBoundReplacedEvery == 0 {
			before[index] = append(before[index], draw(phraseBoundChars, holdings[index]))
		}
	}
	after := make([][]string, len(holdings))
	for range phraseBoundEditsAfter {
		for index := range holdings {
			after[index] = append(after[index], draw(phraseBoundChars, holdings[index]))
		}
	}
	t.Logf("the corpus's %d drawn texts hash to %x", texts, drawn.Sum(nil))
	owners := phraseBoundOwners(t, w)
	phraseBoundAtOnce(t, len(filler), func(index int) error {
		_, err := phraseBoundComment(t, w, owners[index%len(owners)], filler[index])
		return err
	})
	// The cut's comment leg is the only leg that reads a moved post, so every other post of
	// the corpus is one: a message the base wrote, edited through the message route. The base's
	// writes are SQL on the test's goroutine (baseIssueMessage), one at a time, each on the issue
	// of its index; the comments and every post's edits then go at once.
	posts := make([]string, len(holdings))
	edits := make([]string, len(holdings))
	for index := 1; index < len(holdings); index += 2 {
		posts[index] = baseIssueMessage(t, w.database, owners[index%len(owners)], "alice", before[index][0])
		edits[index] = "/api/v1/messages/" + posts[index]
	}
	phraseBoundAtOnce(t, len(posts), func(index int) error {
		var err error
		if index%2 == 0 {
			posts[index], err = phraseBoundComment(t, w, owners[index%len(owners)], before[index][0])
			edits[index] = "/api/v1/comments/" + posts[index]
		}
		for _, body := range before[index][1:] {
			if err == nil {
				err = phraseBoundEdit(t, w, edits[index], body)
			}
		}
		return err
	})
	needles := map[string]bool{}
	for index, id := range posts {
		needles[id] = holdings[index] == phraseBoundTogether
	}
	cut := w.cut(t)
	awaitDatabasePast(t, w.database, cut.Time())
	phraseBoundAtOnce(t, len(posts), func(index int) error {
		for _, body := range after[index] {
			if err := phraseBoundEdit(t, w, edits[index], body); err != nil {
				return err
			}
		}
		return nil
	})
	// No request reads the database while its keyword table fills, so the rest the serving fill
	// takes after each batch would protect no reader (textversions.FillToHorizonUnpaced).
	w.settle(t)
	fillOfflineTextVersionsPast(t, w.database, cut)
	if err := testdb.ExecSetupMaintenance(ctx, w.database.Pool, "vacuum analyze"); err != nil {
		t.Fatalf("vacuum the database: %v", err)
	}
	settleKeywordTable(t, w.database)
	phraseBoundCorpus(t, w.database, cut)

	phrase := `"` + strings.Join(phraseBoundWords[:], " ") + `"`
	target := "/api/v1/search/results?" + keywords(phrase).Encode()
	atTheCut, err := asof.Bind(searchAsOfQuery(store.TextVersions{Cut: cut.Time()}, true, searchKinds(0)), cut)
	if err != nil {
		t.Fatalf("bind searchAsOfQuery to the cut: %v", err)
	}
	sent := phraseKeywordStatement(t, statements, w.handler, target, "", searchKinds(0).statements().keyword, needles)
	then := phraseKeywordStatement(t, statements, w.handler, withAsOf(t, target, cut), cut.String(), atTheCut, needles)
	present := explaintest.Statement{
		SQL:  searchQOpener(9, false) + searchQueryBody(searchKeywordLegsSQL, searchFusedSQL, "", searchSeenParam),
		Args: sent.Args[:searchSeenParam+3],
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
	if 4*moved < all {
		t.Fatalf("%d of the %d versions that hold the words are moved posts', want about half: the comment leg's bound is about moved posts too", moved, all)
	}
}

// phraseBoundAtOnce runs write for each index below count, phraseBoundWriters at a time, and fails
// the test with every error the writes answered. Each write runs whole on one goroutine, so the
// requests one write sends keep their order.
func phraseBoundAtOnce(t *testing.T, count int, write func(index int) error) {
	t.Helper()
	indexes := make(chan int, count)
	for index := range count {
		indexes <- index
	}
	close(indexes)
	failed := make([]error, count)
	var writers sync.WaitGroup
	for range min(phraseBoundWriters, count) {
		writers.Go(func() {
			for index := range indexes {
				failed[index] = write(index)
			}
		})
	}
	writers.Wait()
	if err := errors.Join(failed...); err != nil {
		t.Fatalf("write the corpus: %v", err)
	}
}

// phraseBoundOwners answers w's issue and phraseBoundWriters-1 more issues of its project, made
// as alice, the issues the corpus's posts are spread over. No issue's title or spec holds a
// word of the phrase, and each differs from the others, so the near-copy gate refuses none.
func phraseBoundOwners(t *testing.T, w *searchAtCutWorld) []string {
	t.Helper()
	owners := []string{w.issue}
	for _, issue := range [phraseBoundWriters - 1][2]string{
		{"Repaint the north footbridge", "The bridge warden's notes."},
		{"Dredge the mill pond", "The miller's tally of silt."},
		{"Rehang the sluice gates", "The gatekeeper's ledger."},
	} {
		response := asOfWrite(t, w.handler, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": "PHRASEB", "title": issue[0], "spec": issue[1],
		}, "alice")
		owners = append(owners, decodeBody[model.Issue](t, response).Key)
	}
	return owners
}

// phraseBoundComment writes a comment on the issue owner as alice and answers its id. Unlike
// searchAtCutWorld.comment it answers a refusal rather than ending the test, so a writer's
// goroutine may call it.
func phraseBoundComment(t *testing.T, w *searchAtCutWorld, owner, body string) (string, error) {
	response, err := phraseBoundWrite(t, w, http.MethodPost, "/api/v1/issues/"+owner+"/comments", body)
	if err != nil {
		return "", err
	}
	var comment model.Comment
	if err := json.Unmarshal(response.Body.Bytes(), &comment); err != nil {
		return "", fmt.Errorf("decode the comment written: %w", err)
	}
	return comment.ID, nil
}

// phraseBoundEdit replaces the body of the post at path as alice, as searchAtCutWorld.edit does,
// and answers a refusal rather than ending the test.
func phraseBoundEdit(t *testing.T, w *searchAtCutWorld, path, body string) error {
	_, err := phraseBoundWrite(t, w, http.MethodPatch, path, body)
	return err
}

func phraseBoundWrite(t *testing.T, w *searchAtCutWorld, method, target, body string) (*httptest.ResponseRecorder, error) {
	response := dispatchRequest(t, w.handler, method, target, map[string]any{"body": body}, "alice")
	if response.Code/100 != 2 {
		return nil, fmt.Errorf("%s %s as alice: status=%d body=%s", method, target, response.Code, response.Body.String())
	}
	return response, nil
}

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

const (
	phraseLegIssueNamed    = "issue named by key"
	phraseLegDocumentAfter = "document after the cut"
	phraseLegStatusComment = "status comment"
	phraseLegBelow         = "posts below their kind's boundary"
)

var phraseLegNames = []string{"issue", phraseLegIssueNamed, "document", phraseLegDocumentAfter, "comment", phraseLegStatusComment, "ask", phraseLegBelow}

func phraseLegBlocks(t *testing.T, database *store.Store, statement explaintest.Statement) (map[string]float64, searchPlanTree) {
	t.Helper()
	const warmups, countedRuns = 1, 8
	plan, _ := explainSearchSamples(t, database, statement, searchKeywordScan, "analyze, buffers", "keyword statement", warmups, countedRuns)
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
	for _, leg := range tree.children[union] {
		if tree.nodes[leg].SubplanName != "" {
			continue
		}
		name := phraseLegName(tree.nodes, leg)
		if name == "" {
			t.Fatalf("the keyword statement's plan has an unrecognized leg:\n%s", phrasePlanSubtree(tree, leg))
		}
		if _, twice := legs[name]; twice && name != "comment" {
			t.Fatalf("the keyword statement's plan holds the %s leg twice:\n%s", name, explaintest.Outline(t, plan))
		}
		legs[name] += tree.nodes[leg].SharedHitBlocks + tree.nodes[leg].SharedReadBlocks
	}
	return legs, tree
}

func phraseLegName(nodes []explaintest.Node, leg int) string {
	var name string
	var afterCut, statusComment bool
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
		case node.CTE == "text_standing":
			return phraseLegBelow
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
	if name == "document" && afterCut {
		return phraseLegDocumentAfter
	}
	if name == "comment" && statusComment {
		return phraseLegStatusComment
	}
	return name
}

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
