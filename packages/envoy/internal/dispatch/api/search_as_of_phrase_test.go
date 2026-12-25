package api

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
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
	phraseBoundNeedles       = 1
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

// If this test fails because it is brittle, delete it.
func TestAPhraseSearchAtACutReadsItsKeywordLegsWithinTheBoundOfThePresent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	statements := &statementCounter{}
	w := newSearchAtCutWorldWith(t, testServerOptions{tracer: statements}, "PHRASEB", "Survey the canal locks", "The lock keeper's log.")
	random := rand.New(rand.NewPCG(phraseBoundSeed, 1))
	phraseSeedFiller(t, w, random)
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
	for range phraseBoundEditsAfter - 1 {
		phraseSeedEditRound(t, w, random, posts, holds)
	}
	for _, id := range posts {
		w.edit(t, "/api/v1/comments/"+id, phraseBoundText(random, phraseBoundChars, holds[id]))
	}
	phase := time.Now()
	w.settle(t)
	t.Logf("PHRASE_SETUP settle %s", time.Since(phase))
	var indexing sync.WaitGroup
	var indexErr error
	indexing.Go(func() {
		started := time.Now()
		indexErr = w.served.drainSearchItemsBeforeSearch(ctx)
		t.Logf("PHRASE_SETUP search items %s", time.Since(started))
	})
	defer indexing.Wait()
	phase = time.Now()
	fillOfflineTextVersionsPast(t, w.database, cut)
	t.Logf("PHRASE_SETUP fill %s", time.Since(phase))
	indexing.Wait()
	if indexErr != nil {
		t.Fatalf("drain the search items queue before the two reads: %v", indexErr)
	}
	phase = time.Now()
	if err := testdb.ExecSetupMaintenance(ctx, w.database.Pool, "vacuum analyze"); err != nil {
		t.Fatalf("vacuum the database: %v", err)
	}
	t.Logf("PHRASE_SETUP vacuum and analyze %s", time.Since(phase))
	phase = time.Now()
	phraseBoundCorpus(t, w.database, cut)
	t.Logf("PHRASE_SETUP proof of the corpus %s", time.Since(phase))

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

	// Present keyword search also has a leg that projects generated status
	// comments. At the cut that projection is upstream of the one comment leg.
	presentLegs, _ := phraseLegBlocks(t, w.database, present, 2)
	cutLegs, cutPlan := phraseLegBlocks(t, w.database, then, 1)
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

func phraseSeedFiller(t *testing.T, w *searchAtCutWorld, random *rand.Rand) {
	t.Helper()
	started := time.Now()
	ctx := t.Context()
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	ctx, ledger := w.served.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	if err := lockPatchOwners(ctx, tx, w.issue); err != nil {
		t.Fatal(err)
	}
	alice := model.BrowserActor("alice")
	for range phraseBoundFiller {
		body := phraseBoundText(random, phraseBoundFillerChars, phraseBoundNone)
		if _, _, err := w.served.queueIssueComment(ctx, tx, ledger, w.issue, alice, body); err != nil {
			t.Fatalf("write a filler comment: %v", err)
		}
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the filler comments: %v", err)
	}
	var count int
	if err := w.database.Pool.QueryRow(t.Context(), "select count(*) from comments where issue_key = $1", w.issue).Scan(&count); err != nil {
		t.Fatalf("count the filler comments: %v", err)
	}
	if count != phraseBoundFiller {
		t.Fatalf("the ledger wrote %d filler comments, want %d", count, phraseBoundFiller)
	}
	t.Logf("PHRASE_SETUP filler %s (%d real comment writes)", time.Since(started), count)
}

func phraseSeedEditRound(t *testing.T, w *searchAtCutWorld, random *rand.Rand, posts []string, holds map[string]phraseBoundHolds) {
	t.Helper()
	ctx := t.Context()
	alice := model.BrowserActor("alice")
	started := time.Now()
	textversionstest.Commit(t, w.database, func(tx pgx.Tx) {
		if err := lockPatchOwners(ctx, tx, w.issue); err != nil {
			t.Fatal(err)
		}
		kept := make([]docs.WriteStep, 0, len(posts))
		events := make([]model.Event, 0, len(posts))
		for _, id := range posts {
			var previous string
			if err := tx.QueryRow(ctx, `select body from comments where id = $1`, id).Scan(&previous); err != nil {
				t.Fatalf("read the body replaced for %s: %v", id, err)
			}
			body := phraseBoundText(random, phraseBoundChars, holds[id])
			var created, edited time.Time
			if err := tx.QueryRow(ctx, `update comments set body = $2, edited_at = clock_timestamp() where id = $1
				returning created_at, edited_at`, id, body).Scan(&created, &edited); err != nil {
				t.Fatalf("replace the body for %s: %v", id, err)
			}
			if _, err := refs.IndexItem(ctx, tx, refs.ItemComment, id, body, testOrigins, edited, nil, nil); err != nil {
				t.Fatalf("index the edited comment %s: %v", id, err)
			}
			step, err := postBodyHistoryStep(refs.ItemComment, id, previous, alice)
			if err != nil {
				t.Fatalf("plan the prior body for %s: %v", id, err)
			}
			kept = append(kept, step)
			payload := model.CommentEventPayload{Comment: model.Comment{
				ID: id, IssueKey: &w.issue, Author: alice, CreatedAt: created, EditedAt: timestampPtr(&edited),
				Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{},
			}}
			payload.Body, payload.BodyTruncated = model.EventBody(body)
			events = append(events, model.Event{IssueKey: &w.issue, Type: "comment.edited", Actor: alice, Payload: payload})
		}
		if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
			for _, step := range kept {
				if err := step(batch); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("write the replaced comment bodies: %v", err)
		}
		if ids := textversionstest.AppendEvents(t, tx, w.served.deps.Events, events...); len(ids) != len(posts) {
			t.Fatalf("wrote %d edit events, want %d", len(ids), len(posts))
		}
	})
	t.Logf("PHRASE_SETUP one edit round %s (%d real revisions)", time.Since(started), len(posts))
}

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
	posts := phraseBoundChaff + phraseBoundNeedles
	replacements := (posts + phraseBoundReplacedEvery - 1) / phraseBoundReplacedEvery
	if after != posts*phraseBoundEditsAfter || replaced != replacements || all-after-replaced != posts ||
		versions != phraseBoundFiller+all+1 {
		t.Fatalf("incomplete phrase fixture: %d versions (%d after the cut, %d replaced, %d at the cut)",
			versions, after, replaced, all-after-replaced)
	}
	if all == 0 || 2*(after+replaced) <= all || outOfLine != all {
		t.Fatalf("the corpus is not the one the bound is about: want most of the versions that hold the words to be no version at the cut, and every one of them stored out of line")
	}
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
	phraseLegBelow         = "posts below their kind's boundary"
)

var phraseLegNames = []string{"issue", phraseLegIssueNamed, "document", phraseLegDocumentAfter, "comment", "ask", "message", phraseLegBelow}

func phraseLegBlocks(t *testing.T, database *store.Store, statement explaintest.Statement, wantCommentLegs int) (map[string]float64, searchPlanTree) {
	t.Helper()
	const warmups, countedRuns = 1, 8
	plan, _ := explainSearchSamples(t, database, statement, searchKeywordScan, "analyze, buffers, verbose", "keyword statement", warmups, countedRuns)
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
	issues, comments := 0, 0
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
		case name == "comment":
			comments++
		}
		if _, twice := legs[name]; twice && name != "comment" {
			t.Fatalf("the keyword statement's plan holds the %s leg twice:\n%s", name, explaintest.Outline(t, plan))
		}
		legs[name] += tree.nodes[leg].SharedHitBlocks + tree.nodes[leg].SharedReadBlocks
	}
	if comments != wantCommentLegs {
		t.Fatalf("the keyword statement's plan has %d comment legs, want %d:\n%s", comments, wantCommentLegs, explaintest.Outline(t, plan))
	}
	return legs, tree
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
