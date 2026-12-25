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
	phraseBoundChaff         = 27
	phraseBoundChars         = 24000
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

type phraseBoundEvents struct {
	ids, kinds, bodies []string
}

func (e *phraseBoundEvents) add(id, kind, body string) {
	e.ids = append(e.ids, id)
	e.kinds = append(e.kinds, kind)
	e.bodies = append(e.bodies, body)
}

func (e phraseBoundEvents) write(t *testing.T, w *searchAtCutWorld) {
	t.Helper()
	seedExec(t, w.database, "the phrase corpus events", `
		with appended as (
			insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at)
			select i.key, i.last_seq + p.n::int, p.kind, '{"kind":"user","id":"alice"}',
			       jsonb_build_object('id', p.id, 'issue_key', i.key, 'body', p.body),
			       false, clock_timestamp(), clock_timestamp()
			  from issues i
			  cross join unnest($2::text[], $3::text[], $4::text[]) with ordinality as p(id, kind, body, n)
			 where i.key = $1
			 order by p.n
			returning seq, created_at
		)
		update issues i
		   set last_seq = a.seq, last_event_at = a.created_at, last_event_at_seq = a.seq,
		       updated_at = greatest(i.updated_at, a.created_at)
		  from (select seq, created_at from appended order by seq desc limit 1) a
		 where i.key = $1`, w.issue, e.ids, e.kinds, e.bodies)
}

func seedPhraseBoundCorpus(t *testing.T, w *searchAtCutWorld) (asof.Cut, map[string]bool) {
	t.Helper()
	random := rand.New(rand.NewPCG(phraseBoundSeed, 1))
	var before, after phraseBoundEvents
	for index := range phraseBoundFiller {
		before.add(chosenID("fb000001", index), "comment.created", phraseBoundText(random, phraseBoundFillerChars, phraseBoundNone))
	}
	needles := make(map[string]bool, phraseBoundChaff+1)
	for index := range phraseBoundChaff + 1 {
		id := chosenID("fb000002", index)
		holding := phraseBoundApart
		if index == phraseBoundChaff {
			holding = phraseBoundTogether
		}
		body := phraseBoundText(random, phraseBoundChars, holding)
		first := body
		if index == 0 {
			first = phraseBoundText(random, phraseBoundChars, phraseBoundTogether)
		}
		before.add(id, "comment.created", first)
		if index%phraseBoundReplacedEvery == 0 || index == phraseBoundChaff {
			before.add(id, "comment.edited", body+" revised")
		}
		for edit := range phraseBoundEditsAfter {
			revised := body
			if index == 1 && edit == 0 {
				revised = phraseBoundText(random, phraseBoundChars, phraseBoundTogether)
			}
			after.add(id, "comment.edited", revised+fmt.Sprintf(" revision %d", edit+1))
		}
		needles[id] = index == phraseBoundChaff
	}

	before.write(t, w)
	cut := w.cut(t)
	awaitDatabasePast(t, w.database, cut.Time())
	after.write(t, w)
	seedExec(t, w.database, "the phrase corpus present comments", `
		with versions as (
			select payload->>'id' as id, actor, payload, type, created_at, seq
			  from events
			 where issue_key = $1 and type in ('comment.created', 'comment.edited')
		), latest as (
			select distinct on (id) id, actor, payload, type, created_at,
			       min(created_at) over (partition by id) as written_at
			  from versions
			 order by id, seq desc
		)
		insert into comments (id, issue_key, author, body, created_at, edited_at)
		select id::uuid, $1, actor, payload->>'body', written_at,
		       case when type = 'comment.edited' then created_at end
		  from latest`, w.issue)
	return cut, needles
}

const cutReadsBound = 1.5

// If this test fails because it is brittle, delete it.
func TestAPhraseSearchAtACutReadsItsKeywordLegsWithinTheBoundOfThePresent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	statements := &statementCounter{}
	w := newSearchAtCutWorldWith(t, testServerOptions{tracer: statements}, "PHRASEB", "Survey the canal locks", "The lock keeper's log.")
	cut, needles := seedPhraseBoundCorpus(t, w)
	w.settle(t)
	fillTextVersionsPastUnpaced(t, w.database, cut)
	if err := testdb.ExecSetupMaintenance(ctx, w.database.Pool, "vacuum analyze"); err != nil {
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
	atCut := all - after - replaced
	t.Logf("the keyword table holds %d versions in %d pages; %d of them hold the phrase's words: %d started after the cut, %d were replaced before it, %d are versions at the cut; %d have their vector stored out of line, of %.0f bytes on average",
		versions, pages, all, after, replaced, atCut, outOfLine, size)
	if after == 0 || replaced == 0 || atCut <= 0 || 2*(after+replaced) <= all || outOfLine != all {
		t.Fatalf("the corpus is not the one the bound is about: want versions at the cut, replaced before it, and started after it; most versions that hold the words must be no version at the cut, and every one must be stored out of line")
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
	phraseLegStatusComment = "status comment"
	phraseLegBelow         = "posts below their kind's boundary"
)

var phraseLegNames = []string{"issue", phraseLegIssueNamed, "document", phraseLegDocumentAfter, "comment", phraseLegStatusComment, "ask", "message", phraseLegBelow}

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
