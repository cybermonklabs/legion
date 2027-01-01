//go:build testhooks

// search_as_of_oracle_test.go holds a search at a past time to main's, the frozen oracle
// (cutMainMeaningQuery: its arms are written below, and its ranking of the words is main's text at
// 3925a28f, testdata/words-main-3925a28f-*.sql, which holds {cut} where the time stands), on
// newCutReadsCorpus's fixture, whose tied, positive vectors give real
// responses: the TestASearchAtACutKeepsMainsWindowsAndAnswers cases hold each meaning arm's walk, every
// stage after it, every routed page and each arm's reads to main's by the rules of the walk's
// acceptance (search_as_of_walk_rules_test.go), and
// TestASearchAtACutReadsNoMoreThanMainWhenNearestItemsFail holds each arm's walk and its reads to
// main's. Rule 6 holds the blocks each arm reads under the head's statement at a cut to the blocks
// the same arm reads under main's statement of the same search at the same cut, both measured in
// the same run (cutReadsCostProblems). It holds the fixtures each test adds, and the reads of each
// side's statement those tests compare. cutMainMeaningBody holds a hit by meaning to its own
// visibility and not to the projects its reader may read, which main's program and the head's hold
// it to as well: TestASearchBeforeTheVectorArmsRunNamesNoHiddenRow holds a search to those with the
// vector arms off, and TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswers with them on.
package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apisearch "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func cutMainMeaningQuery(t testing.TB, versions store.TextVersions, ranksFirst bool, scope searchkit.MeaningProjectScopeForTest) string {
	t.Helper()
	cut, words := searchkit.SearchAsOfLiteralForTest(versions), "read-whole"
	if ranksFirst {
		words = "ranks-first"
	}
	return searchkit.SearchQOpenerForTest(12, false) + cutMainWords(t, words, cut) +
		cutMainMeaningBody(cut, cutMainWords(t, words+"-lists", cut), scope, searchkit.SearchMeaningSeenParamForTest)
}

func cutMainWords(t testing.TB, name, cut string) string {
	t.Helper()
	text, err := os.ReadFile("testdata/words-main-3925a28f-" + name + ".sql")
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(text), "{cut}", cut)
}

func cutMainMeaningBody(cut, wordsLists string, scope searchkit.MeaningProjectScopeForTest, seen int) string {
	project := searchkit.MeaningProjectScopeCandidateProjectFuncForTest(searchkit.MeaningOneProjectJoinedForTest)
	issueThen := func(optional bool) string {
		return cutMainRowThen(optional, "issues", "present_issue", "i", "key", asof.IssueUnchangedAfter("present_issue", cut),
			"key", "project_key", "title", "status", "created_by", "updated_at")
	}
	issue := `meaning_issue_candidates as (
  select w.item as issue_key, w.item as id, w.kept->>'title' as issue_title, w.kept->>'status' as issue_status,
         (w.kept->>'updated_at')::timestamptz as updated_at, w.distance
    from ` + cutMainWindows("issue", cut, `e.id`, scope,
		`jsonb_build_object('title', i.title, 'status', i.status, 'updated_at', i.updated_at)`, `
                from public.issues present_issue`+issueThen(false)+`
                join text_versions v on v.kind = 'issue' and v.id = i.key
                left join public.artifacts present_spec on present_spec.issue_key = present_issue.key and present_spec.is_primary, q
               where present_issue.key = e.id
                 and v.body = present_issue.title and v.spec_artifact_id is not distinct from present_spec.id
                 and v.spec_version is not distinct from (select max(n.number) from public.artifact_versions n where n.artifact_id = present_spec.id)
                 and `+refs.VisibleKind("issue", "i.key", searchkit.SearchParamForTest(seen))+
			project("i.project_key")+searchkit.SearchRowFiltersForTest("i.status", "i.created_by", "i.updated_at", searchkit.SearchSinceForTest), "limit $7") + `
),
` + searchkit.SearchMeaningIssueProjectionForTest
	askThen := cutMainRowThen(false, "asks", "present_ask", "k", "id", cutMainAskUnchangedAfter("present_ask", cut),
		"id", "issue_key", "artifact_id", "block_artifact_id", "block_id", "author", "anchor", "edited_at", "created_at")
	ask := `meaning_ask_candidates as (
  select w.kept->>'issue_key' as issue_key, (w.kept->>'artifact_id')::uuid as artifact_id,
         (w.kept->>'block_artifact_id')::uuid as block_artifact_id, w.kept->'anchor' as anchor, w.item as id,
         w.kept->>'block_id' as block_id, w.window_id, w.covers, w.kept->>'issue_title' as issue_title,
         w.kept->>'issue_status' as issue_status, w.kept->>'owner_project' as owner_project, w.kept->>'owner_slug' as owner_slug,
         w.kept->>'owner_name' as owner_name, (w.kept->>'updated_at')::timestamptz as updated_at, w.distance
    from ` + cutMainWindows("ask_part", cut, searchkit.WindowItemUUIDForTest, scope,
		`jsonb_build_object('issue_key', k.issue_key, 'artifact_id', k.artifact_id, 'block_artifact_id', k.block_artifact_id,
                   'anchor', k.anchor, 'block_id', `+searchkit.AskBlockNodeSQLForTest+`, 'issue_title', i.title, 'issue_status', i.status,
                   'owner_project', p.key, 'owner_slug', a.slug, 'owner_name', a.name, 'updated_at', coalesce(i.updated_at, k.created_at))`, `
                from public.asks present_ask`+askThen+`
                join `+searchkit.SearchAsOfVersionThenForTest("ask", "k", cut)+` on true
                left join public.issues present_issue on present_issue.key = k.issue_key`+issueThen(true)+`
                left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
                left join projects p on p.key = a.project_key, q
               where present_ask.id = `+searchkit.WindowItemUUIDForTest+`
                 and v.body = present_ask.question || ' ' || ask_search_suffix(present_ask.options, present_ask.answer)
                 and `+refs.VisibleKind("ask", "k.id::text", searchkit.SearchParamForTest(seen))+
			project("coalesce(i.project_key, p.key)")+searchkit.SearchRowFiltersForTest("i.status", "k.author", "coalesce(k.edited_at, k.created_at)", searchkit.SearchSinceForTest), *searchkit.SearchWindowLimitForTest()) + `
),
` + searchkit.SearchMeaningAskProjectionForTest
	messageThen := cutMainRowThen(false, "messages", "present_message", "m", "id", cutMainMessageUnchangedAfter("present_message", cut),
		"id", "issue_key", "author", "edited_at", "created_at")
	message := `meaning_message_candidates as (
  select w.kept->>'issue_key' as issue_key, w.item as id, w.window_id, w.covers, w.kept->>'issue_title' as issue_title,
         w.kept->>'issue_status' as issue_status, (w.kept->>'updated_at')::timestamptz as updated_at, w.distance
    from ` + cutMainWindows("message_block", cut, searchkit.WindowItemUUIDForTest, scope,
		`jsonb_build_object('issue_key', m.issue_key, 'issue_title', i.title, 'issue_status', i.status, 'updated_at', i.updated_at)`, `
                from public.messages present_message`+messageThen+`
                join `+searchkit.SearchAsOfVersionThenForTest("message", "m", cut)+` on true
                join public.issues present_issue on present_issue.key = m.issue_key`+issueThen(false)+`, q
               where present_message.id = `+searchkit.WindowItemUUIDForTest+`
                 and present_message.deleted_at is null and v.body = present_message.body
                 and `+refs.VisibleKind("message", "m.id::text", searchkit.SearchParamForTest(seen))+
			project("i.project_key")+searchkit.SearchRowFiltersForTest("i.status", "m.author", "coalesce(m.edited_at, m.created_at)", searchkit.SearchSinceForTest), *searchkit.SearchWindowLimitForTest()) + `
),
` + searchkit.SearchMeaningMessageProjectionForTest
	arms := searchkit.SearchMeaningUnindexedKindsForTest
	return "meaning_projects as materialized (select p.key from projects p),\n" +
		searchkit.JoinMeaningSearchArmsForTest(arms, [...]string{issue, "", "", ask, message}) +
		searchkit.SearchMeaningRankedPageForTest(wordsLists, searchkit.SearchFusedSQLForTest, "", searchkit.SearchAsOfTextsForTest, searchkit.SearchAsOfShownForTest, seen, arms)
}

func cutMainWindows(kind, cut, item string, scope searchkit.MeaningProjectScopeForTest, kept, check, limit string) string {
	walk := ""
	if scope == searchkit.MeaningOneProjectForTest {
		walk = " and x.project_key = $2"
	}
	return `(
      select tested.window_id, tested.covers, tested.item, tested.distance, tested.kept
        from (
          select e.id as window_id, e.covers, ` + item + ` as item, e.distance,
                 (select ` + kept + check + `
                   limit 1) as kept
            from (
              select x.id, x.covers, x.embedding <=> $9::vector as distance
                from embeddings x
               where x.kind = '` + kind + `' and x.embedding is not null and x.model = $11 and x.embedded_at <= ` + cut + walk + `
               order by x.embedding <=> $9::vector
              offset 0
            ) e
          offset 0
        ) tested
       where tested.kept is not null
       ` + limit + `
    ) w`
}

func cutMainRowThen(optional bool, table, present, as, key, unchanged string, columns ...string) string {
	now := make([]string, len(columns))
	then := make([]string, len(columns))
	for index, column := range columns {
		now[index] = present + "." + column
		then[index] = "x." + column
	}
	alias := as + "_unchanged"
	held := alias + ".unchanged"
	join, on := "cross join", ""
	if optional {
		join, on = "left join", " on true"
	}
	return `
                cross join lateral (select ` + unchanged + ` as unchanged offset 0) ` + alias + `
                ` + join + ` lateral (
                  select ` + strings.Join(now, ", ") + ` where ` + held + `
                  union all
                  select ` + strings.Join(then, ", ") + ` from ` + table + ` x where x.` + key + ` = ` + present + `.` + key + ` and not ` + held + `
                ) ` + as + on
}

const (
	cutMainAskStateList     = `('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed')`
	cutMainMessageStateList = `('message.created', 'message.answered', 'message.edited', 'message.deleted')`
)

func cutMainAskUnchangedAfter(ask, cut string) string {
	return `coalesce((select bool_and(e.created_at <= ` + cut + `)
		from public.events e
		where e.payload->>'id' = ` + ask + `.id::text and e.type in ` + cutMainAskStateList + ` and e.created_at > '-infinity'), false)`
}

func cutMainMessageUnchangedAfter(message, cut string) string {
	return `(` + message + `.created_at <= ` + cut + ` and coalesce((select bool_and(e.created_at <= ` + cut + `)
		from public.events e
		where e.payload->>'id' = ` + message + `.id::text and e.type in ` + cutMainMessageStateList + `), true))`
}

// TestASearchAtACutReadsNoMoreThanMainWhenNearestItemsFail holds each meaning arm of a search of
// one project at a past time, on newCutReadsCorpus's fixture without its tie group, to main's,
// the frozen oracle (cutMainMeaningQuery) of the same scope with the same arguments, at the same
// cut: its walk by rules 1 to 4 of the walk's acceptance (cutWalksHold), and its reads by rule 6,
// no more blocks under the head's statement than under main's (cutReadsHold). It reads both
// statements in the same database, in the same run and under the same scan settings
// (cutReadsSampler). Counting whole arms includes both the ordered walk and the tests of windows
// that fail before the LIMIT. It plants the control that makes the issue arm's check twice
// (cutControlReadsDoubledCheck).
//
// Two in three items changed after the cut, so most windows fail their check. Main's statement reads
// three to four blocks more than the head's in a window that passes, and about two more in one that
// fails. A row lookup reads three on this fixture. So an arm that looks up a row in each window reads
// more than main's once most windows fail, and an arm whose windows all pass can hide the lookup.
// If this test fails because it is brittle, delete it.
func TestASearchAtACutReadsNoMoreThanMainWhenNearestItemsFail(t *testing.T) {
	t.Parallel()
	built := newCutReadsCorpus(t, cutReadsCounts, cutReadsCorpusOptions{})
	database, cut := built.database, built.cut
	args := searchMeaningArgumentsAtACut(t, database, cut, *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: searchAtCutQuery, Project: built.project, Limit: searchkit.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer}), true, (&apitest.FakeEmbedder{}).Identity())
	liveSQL, err := asof.Bind(searchkit.SearchAsOfMeaningScopedQueryForTest(store.TextVersions{Cut: cut.Time()}, true, 0), cut)
	if err != nil {
		t.Fatal(err)
	}
	mainSQL, err := asof.Bind(cutMainMeaningQuery(t, store.TextVersions{Cut: cut.Time()}, true, searchkit.MeaningOneProjectForTest), cut)
	if err != nil {
		t.Fatal(err)
	}
	live, main := explaintest.Statement{SQL: liveSQL, Args: args}, explaintest.Statement{SQL: mainSQL, Args: args[:searchkit.SearchWordsParamForTest-1]}
	raw := cutWalkRawCounts(t, database, cut, live)
	for _, every := range []int{2, 3} {
		cutReadsChangeEvery(t, database, every, "")
	}
	label, kinds := "changed=2/3 reader=all", searchKindsAsked(searchkit.SearchMeaningUnindexedKindsForTest)
	cutWalksHold(t, database, raw, main, cutWalkSides(t, database, live, kinds), cutWalkSides(t, database, main, kinds), label)
	sampler := cutReadsSampler{database: database}
	headReads, _ := cutReadsHold(t, sampler, live, main, label)
	cutControlReadsDoubledCheck(t, sampler, live, headReads, label)
}

// Each text that holds neither word has one rank, so the last change of its issue decides whether it
// is among the hundred of its kind that a page can show. The rest reach the page as a number.
func TestASearchAtACutOfManyTextsOfOneRankAnswersAsMainDoes(t *testing.T) {
	t.Parallel()
	built := newCutReadsCorpus(t, cutReadsFewerCounts(), cutReadsCorpusOptions{})
	ctx, database := t.Context(), built.database
	var at time.Time
	if err := database.Pool.QueryRow(ctx, `select percentile_disc(0.85) within group (order by created_at) from corpus.events`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	cut := asof.CutAt(at)
	var changed, replaced int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from public.issues where created_at <= $1 and updated_at > $1),
		       (select count(*) from public.search_text_versions v where v.started_at > $1 and exists (
		          select from public.search_text_versions o where o.kind = v.kind and o.id = v.id and o.started_at <= $1))`, cut.Time()).Scan(&changed, &replaced); err != nil {
		t.Fatal(err)
	}
	if changed == 0 || replaced == 0 {
		t.Fatalf("after the time asked for %d issues change and %d texts get a newer version, want some of both", changed, replaced)
	}
	for _, half := range []bool{false, true} {
		if half {
			cutReadsShowOneItemIn(t, database, 2)
		}
		raw := map[string]map[string]map[string]int{}
		for _, project := range []string{"", built.project} {
			label := fmt.Sprintf("a search of project %q by a reader who may see half the items %t:", project, half)
			search := cutSearchAt(t, database, cut, (&apitest.FakeEmbedder{}).Identity(), "", raw, false,
				*searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "absentword OR -otherabsentword", Project: project,
					Limit: apisearch.SearchMaxLimitForTest, Who: model.BrowserActor("alice"), Viewer: apitest.EveryProjectViewer}))
			var words struct{ Others []json.RawMessage }
			if err := json.Unmarshal(search.live.Args[searchkit.SearchWordsParamForTest-1].(json.RawMessage), &words); err != nil {
				t.Fatal(err)
			}
			beyond := map[string]int{}
			for _, group := range words.Others {
				others := cutOthersRead(t, group)
				beyond[others.kind] += len(others.ids)
			}
			for _, kind := range searchkit.SearchIndexedKindsForTest {
				if want := !half || kind == "document" || kind == "issue"; want && beyond[kind] == 0 {
					t.Errorf("%s every text of kind %s can reach the page, want more of one rank than it takes: %v", label, kind, beyond)
				}
			}
			head, main := cutSideReadOf(t, database, cutUnpaged(t, search.live), ""), cutSideReadOf(t, database, cutEveryRow(search.main), "")
			for at, stage := range cutStageReads {
				cutStageHolds(t, label+" "+stage.name, head.stages[at], main.stages[at])
			}
			cutStageHolds(t, label+" full reachable sequence", cutResponseRows(t, head.rows), cutResponseRows(t, main.rows))
		}
	}
}

// The TestASearchAtACutKeepsMainsWindowsAndAnswers cases hold a search at a past time to main's, the frozen
// oracle (cutMainMeaningQuery), on the same database by the six rules of the walk's acceptance:
// rules 1 to 4 for each meaning arm's walk (cutWalkRules), rule 5 for every stage after it
// (cutStageProblems) and rule 6 for each arm's reads, no more blocks under the head's statement
// than under main's statement of the same search at the same cut (cutReadsCostProblems). Each
// rule has a control, which plants the rule's fault on a copy of what the head's side gave and
// fails unless that rule's checker finds it (cutControl, cutControlReadsExtraScan); rule 6 has a
// second, which runs main's statement on both sides and fails unless its checker finds nothing and
// each arm reads the same blocks (cutControlReadsMainAsHead), with its own control, which plants a
// read of one block in each arm and fails unless that comparison finds it
// (cutControlReadsPlantedRead), and a third, which makes the issue arm's check twice for each
// window and fails unless that arm then reads more blocks than under the head's own statement
// (cutControlReadsDoubledCheck).
//
// It runs two scenarios of newCutReadsCorpus's fixture: original, whose forty tied windows of each
// kind stand at the front of each arm's list, and one_message_crosses_cap, where one message holds
// more windows at one vector than the window limit (cutReadsCrossingFixture). Each adds an ask of
// no issue on a document of the project searched (cutReadsDocumentAsk), original adds an issue row
// with no whole-issue event in that project with a message and three asks on it and one in
// another project with one ask on it (cutReadsEventlessIssue). one_message_crosses_cap runs with no
// item, one in twenty and one in two changed after the cut, each for every reader and for a reader who
// may see few. original runs with no item changed for every reader, and with one in two changed for
// each reader. The graph nodes that hide items from a reader of few are written with the triggers off
// whose marks no search reads (cutReadsWriteNodes: backlinks, question revisions, comment lists).
// In original each reader's case is a test of its own, since both readers' searches
// together exceed the 60 s case cap on a busy machine, over a corpus of a quarter of cutScenarioCounts
// with every message and ask window kept: those two arms must hold more windows than their limit.
// The cases of one_message_crosses_cap run one after another to fit a test server's 3 GiB: each
// PostgreSQL backend keeps the memory its largest statement took until its connection closes.
// Each of these tests runs before the parallel tests of its shard: beside them its searches get too
// little CPU to end within the cap on a busy machine.
//
// In each case it holds the search of the project searched (searchAsOfMeaningScopedQuery against
// main's meaningOneProject) by rules 1 to 5 (cutSearchHolds) and by rule 6 (cutReadsHold).
// In original each case holds three searches more by rules 1 to 6, each a case of its own: the
// search that names no project (searchAsOfMeaningQuery against main's meaningEveryProject), whose
// ask and message arms keep the posts of every project; and two searches of the project
// narrowed by a filter (cutReadsFilters), one by the status most of its issues hold, whose arms
// read each issue's status at the cut (searchAsOfIssueStatus), and one by an updated_since that
// some posts pass and some fail, whose post arms read each post's written time at the cut
// (searchAsOfPostFilters). In the status search, every case for both readers also holds the
// head's issue arm to reading at least one version and fewer versions than the windows it
// checks (cutReadsVersionHolds): row filters must run before the version read, even under a plan
// of main that reads a version for every window and so lets the old order pass rule 6.
// In original the search of the project searched is a case of its own too, naming_the_project, and
// the four searches of a case run beside each other: each only reads the case's database, which
// no other case reads or changes, and each routes its pages through a server of its own
// (cutSearch.routes), so that the statements a route sends, and the rows its meaning search
// scanned, are its own.
// With nothing changed and every reader, it plants the controls of rules 1, 2 and 5 in original
// (cutControlTies, cutControlPage) and those of rules 3 and 4 in one_message_crosses_cap
// (cutControlCrossing), and requires there that main's message arm holds the run of one owner
// that crosses the limit, so that the scenario cannot stop testing rule 3 unseen; in each scenario
// it requires that the ask arm keeps the ask of no issue on both sides (cutKeepsDocumentAsk) and
// plants the two controls of rule 6 on the search of the project searched
// (cutControlReadsMainAsHead, cutControlReadsExtraScan). In one_message_crosses_cap, one extra
// scan of embeddings leaves the head's message arm below main's read count, so that control
// plants three scans in the head's message arm. In original it also requires that each side keeps
// of the eventless issues' posts what main's test keeps (cutKeepsEventlessIssuePosts),
// and plants the control of the ask and message arms' test that a post's issue exists at the cut
// (cutControlEventlessIssue) and, on each of the two filtered searches, the control of those arms'
// status and updated_since filters (cutControlPostFilters). In the status search, it plants the
// control that reads the issue's version for every window before the arm's filters and fails
// unless the version-read checker finds it (cutControlReadsVersion). In each case, each scenario
// plants the control of the read count that makes the issue arm's check twice on the search of the
// project searched (cutControlReadsDoubledCheck).
//
// The undegraded-page assertion has its own control, once in one_message_crosses_cap with nothing
// changed and every reader: cutControlDegradedPage holds the meaning statement behind a table
// lock until a 100 ms bound on that statement alone ends it, and requires cutRoutedPageCheck to
// report meaning_timeout.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // beside parallel tests it exceeds the 60 s case cap on a busy machine.
func TestASearchAtACutKeepsMainsWindowsAndAnswersWithNoChanges(t *testing.T) {
	holdOriginalWindowProfile(t, 0)
}

//nolint:paralleltest // beside parallel tests it exceeds the 60 s case cap on a busy machine.
func TestASearchAtACutKeepsMainsWindowsAndAnswersAfterOneInTwoChanges(t *testing.T) {
	holdOriginalWindowProfile(t, 2)
}

//nolint:paralleltest // beside parallel tests it exceeds the 60 s case cap on a busy machine.
func TestASearchAtACutKeepsMainsWindowsAndAnswersAfterOneInTwoChangesForAReaderOfFew(t *testing.T) {
	holdOriginalCut(t, cutReadsCase{every: 2, few: true})
}

//nolint:paralleltest // beside parallel tests it exceeds the 60 s case cap on a busy machine.
func TestASearchAtACutKeepsMainsWindowsAndAnswersWhenAMessageCrossesTheCap(t *testing.T) {
	holdCrossingCut(t, 0)
}

//nolint:paralleltest // beside parallel tests it exceeds the 60 s case cap on a busy machine.
func TestASearchAtACutKeepsMainsWindowsAndAnswersWhenAMessageCrossesTheCapAfterOneInTwentyChanges(t *testing.T) {
	holdCrossingCut(t, 20)
}

//nolint:paralleltest // beside parallel tests it exceeds the 60 s case cap on a busy machine.
func TestASearchAtACutKeepsMainsWindowsAndAnswersWhenAMessageCrossesTheCapAfterOneInTwoChanges(t *testing.T) {
	holdCrossingCut(t, 2)
}

func holdOriginalCut(t *testing.T, c cutReadsCase) {
	t.Helper()
	holdCutCase(t, storetest.OpenFilled(t, cutScenarioFilled(t, false)), false, c, make(map[string]map[string]map[string]int, 2), apisearch.SearchMaxLimitForTest)
}

func holdOriginalWindowProfile(t *testing.T, every int) {
	t.Helper()
	t.Run(cutScenarioName(false), func(t *testing.T) {
		rawByProject := make(map[string]map[string]map[string]int, 2)
		for _, c := range cutReadsCasesOf(every) {
			t.Run(c.Name(), func(t *testing.T) {
				t.Cleanup(searchWindowPhase(t, "reader"))
				done := searchWindowPhase(t, "acquire-filled")
				database := storetest.OpenFilled(t, cutScenarioFilled(t, true))
				done()
				holdCutCase(t, database, false, c, rawByProject, searchkit.SearchDefaultLimit)
			})
		}
	})
}

func searchWindowPhase(t *testing.T, phase string) func() {
	t.Helper()
	if !strings.HasPrefix(t.Name(), "TestASearchAtACutKeepsMainsWindowsAndAnswers") {
		return func() {}
	}
	start := time.Now()
	return func() {
		t.Logf("search-window-phase case=%s phase=%s start_ns=%d elapsed_ns=%d",
			t.Name(), phase, start.UnixNano(), time.Since(start).Nanoseconds())
	}
}

func holdCrossingCut(t *testing.T, every int) {
	t.Helper()
	t.Run(cutScenarioName(true), func(t *testing.T) {
		rawByProject := make(map[string]map[string]map[string]int, 1)
		done := searchWindowPhase(t, "acquire-filled")
		database := newCutReadsCorpus(t, cutScenarioCounts(), cutReadsCorpusOptions{ties: true, compact: true}).database
		done()
		written := fillCutScenario(t, database, true, every)
		if every > 0 {
			done := searchWindowPhase(t, "write-crossing-changes")
			cutReadsChangeEvery(t, database, every, written.crossingMessage)
			done()
		}
		for _, c := range cutReadsCasesOf(every) {
			t.Run(c.Name(), func(t *testing.T) {
				t.Cleanup(searchWindowPhase(t, "reader"))
				holdCutCase(t, database, true, c, rawByProject, searchkit.SearchDefaultLimit)
			})
		}
	})
}

func cutScenarioName(crossing bool) string {
	if crossing {
		return "one_message_crosses_cap"
	}
	return "original"
}

func holdCutCase(t *testing.T, database *store.Store, crossing bool, c cutReadsCase, rawByProject map[string]map[string]map[string]int, pageSize int) {
	t.Helper()
	done := searchWindowPhase(t, "prepare-routes")
	project := readCutReadsCorpus(t, database).project
	written := readCutScenario(t, database, crossing)
	cut, documentAsk, eventless := written.cut, written.documentAsk, written.eventless
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{searchAtCutQuery: apitest.QueryVector()}}
	newRoutes := func() cutServer {
		statements := &apitest.StatementCounter{}
		handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
			Store: database, Tracer: statements, Embedder: embedder, CutStatementBound: cutRoutedStatementBound,
		})
		scans := &cutScans{}
		(*api.ServerSearchScannedForTest(served)) = scans.Record
		return cutServer{handler: handler, served: served, statements: statements, scans: scans}
	}
	identity := embedder.Identity()
	alice := model.BrowserActor("alice")
	aliceSees, err := access.Resolve(t.Context(), database.Pool, alice)
	if err != nil {
		t.Fatalf("resolve what alice may read: %v", err)
	}
	controls := c.every == 0 && !c.few
	holdRanked := pageSize == searchkit.SearchDefaultLimit
	scoped := cutSearchAt(t, database, cut, identity, "", rawByProject, holdRanked,
		*searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: searchAtCutQuery, Project: project, Limit: pageSize, Who: alice, Viewer: aliceSees}))
	if controls {
		kinds := searchKindsAsked(searchkit.SearchMeaningUnindexedKindsForTest)
		for _, kind := range kinds {
			var windows int
			for _, count := range scoped.raw[kind] {
				windows += count
			}
			if limit := cutWalkLimit(kind); windows <= limit {
				t.Fatalf("the %s walk has %d input windows, want more than its limit %d", kind, windows, limit)
			}
		}
	}
	scoped.routes = newRoutes()
	var others, filtered []cutSearch
	if !crossing {
		status, since := cutReadsFilters(t, database, project, cut)
		writtenSince := cutSearchAt(t, database, cut, identity, "updated_since", rawByProject, holdRanked,
			*searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: searchAtCutQuery, Project: project, Since: &since, Limit: pageSize, Who: alice, Viewer: aliceSees}))
		filtered = []cutSearch{
			cutSearchAt(t, database, cut, identity, "status_"+status, rawByProject, holdRanked,
				*searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: searchAtCutQuery, Project: project, Status: status, Limit: pageSize, Who: alice, Viewer: aliceSees})),
			writtenSince,
		}
		others = append([]cutSearch{cutSearchAt(t, database, cut, identity, "naming_no_project", rawByProject, holdRanked,
			*searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: searchAtCutQuery, Limit: pageSize, Who: alice, Viewer: aliceSees}))}, filtered...)
		for at := range others {
			others[at].routes = newRoutes()
		}
	}
	done()
	done = searchWindowPhase(t, "write-reader-changes")
	if crossing {
		if c.few {
			cutReadsFewItems(t, database, true)
		}
	} else {
		cutReadsCaseChanges(t, database, c, written.crossingMessage)
	}
	done()
	sampler := cutReadsSampler{database: database}
	if !crossing {
		done := searchWindowPhase(t, "planner-fence")
		sampler = holdCutPlannerInputs(t, database)
		done()
	}
	label := cutScenarioName(crossing) + " " + c.label()
	holdScoped := func(t *testing.T) {
		defer searchWindowPhase(t, "scoped-checks")()
		arms, pages := cutSearchHolds(t, database, cut, scoped, label)
		if crossing {
			message := arms["message"]
			_, run, crossed := cutWalkCrossing(message.main, message.limit)
			owner := refs.ItemMessage.WindowOwnerKey(written.crossingMessage)
			if !crossed || run.owners[owner] != message.limit {
				t.Errorf("%s: main's message arm does not keep %d windows of %s in a run crossing the cap", label, message.limit, owner)
			}
		}
		switch {
		case controls && crossing:
			cutControlCrossing(t, arms["message"])
			cutControlDegradedPage(t, database, embedder, cut, scoped, label)
		case controls:
			for _, kind := range searchKindsAsked(searchkit.SearchMeaningUnindexedKindsForTest) {
				cutControlTies(t, arms[kind])
			}
			cutControlPage(t, pages[0])
			cutKeepsEventlessIssuePosts(t, arms, eventless, label)
			cutControlEventlessIssue(t, database, scoped, arms, cut, label)
		}
		headReads, mainReads := cutReadsHold(t, sampler, scoped.live, scoped.main, label)
		if controls {
			cutKeepsDocumentAsk(t, arms["ask"], documentAsk, label)
			cutControlReadsMainAsHead(t, sampler, scoped.main, mainReads, label)
			cutControlReadsExtraScan(t, sampler, scoped.live, mainReads, label, crossing)
		}
		cutControlReadsDoubledCheck(t, sampler, scoped.live, headReads, label)
	}
	if crossing {
		holdScoped(t)
		return
	}
	t.Run("naming_the_project", func(t *testing.T) {
		t.Parallel()
		holdScoped(t)
	})
	for _, other := range others {
		t.Run(other.name, func(t *testing.T) {
			t.Parallel()
			defer searchWindowPhase(t, "other-checks")()
			caseLabel := label + " " + other.name
			arms, _ := cutSearchHolds(t, database, cut, other, caseLabel)
			statusFiltered := other.query.Get("status") != ""
			if controls && slices.ContainsFunc(filtered, func(search cutSearch) bool { return search.name == other.name }) {
				cutControlPostFilters(t, database, other, arms, cut, caseLabel)
			}
			if controls && statusFiltered {
				cutControlReadsVersion(t, sampler, other.live, cut, caseLabel)
			}
			headReads, _ := cutReadsHold(t, sampler, other.live, other.main, caseLabel)
			if statusFiltered {
				cutReadsVersionHolds(t, headReads, "issue", caseLabel)
			}
		})
	}
}

func cutScenarioCounts() asOfSyntheticCounts {
	counts := cutReadsCounts
	counts.issues, counts.issueWindows = 700, 700
	counts.documents, counts.issueComments = 400, 600
	counts.documentWindows, counts.commentWindows = 320, 320
	return counts
}

func cutScenarioFilled(t *testing.T, full bool) storetest.Filled {
	counts := cutScenarioCounts()
	if !full {
		whole := counts
		counts = counts.scaled(0.25)
		counts.projects, counts.messageWindows, counts.askWindows = whole.projects, whole.messageWindows, whole.askWindows
	}
	corpus := cutReadsCorpusFilled(t, counts, cutReadsCorpusOptions{ties: true, unindexed: true})
	return storetest.Filled{Key: corpus.Key + ", original (cutScenarioFilled)",
		Fill: func(ctx context.Context, database *store.Store) error {
			defer searchWindowPhase(t, "fill-template")()
			done := searchWindowPhase(t, "fill-base-corpus")
			if err := corpus.Fill(ctx, database); err != nil {
				return err
			}
			done()
			fillCutScenario(t, database, false, 0)
			done = searchWindowPhase(t, "finish-indexes-and-analyze")
			asOfSyntheticFinish(t, database, "128MB", 0)
			done()
			if apitest.RetiredGraphStands(t, database) {
				t.Fatal("the historical corpus rebuilt the retired embeddings_cosine index")
			}
			return nil
		}}
}

func fillCutScenario(t *testing.T, database *store.Store, crossing bool, every int) cutScenarioWrites {
	t.Helper()
	defer searchWindowPhase(t, "scenario-writes-and-cut")()
	project := readCutReadsCorpus(t, database).project
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{searchAtCutQuery: apitest.QueryVector()}}
	handler, _, served, stop := testserver.NewStoppableTestServer(t, testserver.TestServerOptions{Store: database, Embedder: embedder})
	defer stop()
	cutNow := func() asof.Cut {
		defer searchWindowPhase(t, "drain-and-take-cut")()
		testserver.AwaitBackgroundWrites(t, served)
		testserver.SafeHorizon(t, served)
		stop()
		return cutReadsCutNowWith(t, database, fillOfflineTextVersionsPast)
	}
	written := cutScenarioWrites{documentAsk: cutReadsDocumentAsk(t, database, handler, served, embedder, project)}
	if crossing && every == 0 {
		seedCutIssueWalk(t, database, embedder, project)
		seedCutAskWalk(t, database, embedder, project, written.documentAsk)
	}
	if crossing {
		written.cut, written.crossingMessage = cutReadsCrossingFixture(t, database, handler, embedder, project, every, cutNow)
	} else {
		written.eventless = cutReadsEventlessIssue(t, database, handler, served, embedder, project)
		written.cut = cutNow()
	}
	recordCutScenario(t, database, written)
	return written
}

type cutScenarioWrites struct {
	cut                          asof.Cut
	documentAsk, crossingMessage string
	eventless                    cutEventlessIssue
}

const cutScenarioTable = "corpus.cut_scenario"

const cutScenarioCut = "cut"

func cutScenarioTexts(written *cutScenarioWrites) map[string]*string {
	return map[string]*string{
		"document_ask": &written.documentAsk, "issue": &written.eventless.issue,
		"message": &written.eventless.message, "no_block": &written.eventless.noBlock,
		"block_here": &written.eventless.blockHere, "block_elsewhere": &written.eventless.blockElsewhere,
		"other_issue": &written.eventless.otherIssue, "other_ask": &written.eventless.otherAsk,
	}
}

func recordCutScenario(t *testing.T, database *store.Store, written cutScenarioWrites) {
	t.Helper()
	named := map[string]string{cutScenarioCut: written.cut.String(), "crossing_message": written.crossingMessage}
	for name, text := range cutScenarioTexts(&written) {
		named[name] = *text
	}
	names := slices.Sorted(maps.Keys(named))
	values := make([]string, len(names))
	for at, name := range names {
		values[at] = named[name]
	}
	if _, err := database.Pool.Exec(t.Context(), `create table `+cutScenarioTable+` (name text primary key, value text not null)
		with (autovacuum_enabled = false, toast.autovacuum_enabled = false)`); err != nil {
		t.Fatalf("create %s: %v", cutScenarioTable, err)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into `+cutScenarioTable+` select * from unnest($1::text[], $2::text[])`,
		names, values); err != nil {
		t.Fatalf("record what the scenario wrote in %s: %v", cutScenarioTable, err)
	}
}

func readCutScenario(t *testing.T, database *store.Store, crossing bool) cutScenarioWrites {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select name, value from `+cutScenarioTable)
	if err != nil {
		t.Fatalf("read what the scenario wrote: %v", err)
	}
	pairs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var pair [2]string
		return pair, row.Scan(&pair[0], &pair[1])
	})
	if err != nil {
		t.Fatalf("read what the scenario wrote: %v", err)
	}
	named := make(map[string]string, len(pairs))
	for _, pair := range pairs {
		named[pair[0]] = pair[1]
	}
	cut, err := asof.ParseCut(named[cutScenarioCut])
	if err != nil {
		t.Fatalf("%s holds no cut of the scenario (%q): %v", cutScenarioTable, named[cutScenarioCut], err)
	}
	written := cutScenarioWrites{cut: cut, crossingMessage: named["crossing_message"]}
	if crossing && written.crossingMessage == "" {
		t.Fatalf("%s holds no crossing message", cutScenarioTable)
	}
	for name, text := range cutScenarioTexts(&written) {
		if named[name] == "" && (!crossing || name == "document_ask") {
			t.Fatalf("%s holds no %s: %v", cutScenarioTable, name, named)
		}
		*text = named[name]
	}
	return written
}

type cutSearch struct {
	name       string
	query      url.Values
	pageSize   int
	routes     cutServer
	live, main explaintest.Statement
	holdRanked bool
	omitted    json.RawMessage
	raw        map[string]map[string]int
}

type cutServer struct {
	handler    http.Handler
	served     *api.ServerForTest
	statements *apitest.StatementCounter
	scans      *cutScans
}

type cutScans struct {
	mu      sync.Mutex
	scanned []cutScan
}

type cutScan struct {
	response displaymodel.SearchResponse
	err      error
}

func (s *cutScans) Record(response displaymodel.SearchResponse) {
	var copied displaymodel.SearchResponse
	encoded, err := json.Marshal(response)
	if err == nil {
		err = json.Unmarshal(encoded, &copied)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scanned = append(s.scanned, cutScan{response: copied, err: err})
}

func (s *cutScans) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scanned = nil
}

func (s *cutScans) one(t *testing.T, label string) displaymodel.SearchResponse {
	t.Helper()
	s.mu.Lock()
	scanned := s.scanned
	s.mu.Unlock()
	if len(scanned) != 1 {
		t.Fatalf("%s: the route's meaning search scanned %d answers, want 1", label, len(scanned))
	}
	if scanned[0].err != nil {
		t.Fatalf("%s: copy the answer the route's meaning search scanned: %v", label, scanned[0].err)
	}
	return scanned[0].response
}

func searchMeaningArgumentsAtACut(t testing.TB, database *store.Store, cut asof.Cut, parameters searchkit.SearchParametersForTest, ranksFirst bool, identity string) []any {
	t.Helper()
	ctx := asof.WithCut(t.Context(), cut)
	arguments := searchkit.SearchMeaningQueryArgumentsForTest(ctx, parameters, apitest.QueryVector(), identity)
	if !ranksFirst {
		return arguments
	}
	words, err := searchkit.SearchAsOfHeldWordsForTest(ctx, database.Pool, searchkit.SearchAsOfWordsQueryForTest(store.TextVersions{Cut: cut.Time()}, parameters.Kinds), parameters)
	if err != nil {
		t.Fatalf("rank the texts that hold the words of %q: %v", parameters.Text, err)
	}
	return append(arguments, words)
}

func cutRankedWordArguments(t *testing.T, database *store.Store, cut asof.Cut, parameters searchkit.SearchParametersForTest, identity string) ([]any, json.RawMessage) {
	t.Helper()
	ctx := asof.WithCut(t.Context(), cut)
	query := searchkit.SearchAsOfWordsQueryForTest(store.TextVersions{Cut: cut.Time()}, parameters.Kinds)
	const prefix = "row_number() over (partition by t.kind order by "
	const suffix = " desc, t.id) as place"
	_, order, found := strings.Cut(query, prefix)
	updated, _, hasPlace := strings.Cut(order, suffix)
	if !found || !hasPlace || strings.Count(query, prefix) != 1 || strings.Count(query, suffix) != 1 {
		t.Fatal("the cut's word query no longer names one order for tied texts")
	}
	query = strings.Replace(query, suffix, suffix+",\n         "+updated+" as updated_at", 1)
	query = strings.TrimSpace(query) + `,
       (select coalesce(json_agg(omitted), '[]') from (
          select v.kind, v.id, v.r, null::timestamptz as updated_at
            from text_visible v where v.r < v.bound
          union all
          select t.kind, t.id, b.r, t.updated_at
            from text_tied t join text_bounds b on b.kind = t.kind where t.place > $3
        ) omitted)`
	var words core.RankedWords
	var omitted json.RawMessage
	if err := database.Pool.QueryRow(ctx, query, searchkit.SearchAsOfWordsArgumentsForTest(parameters)...).
		Scan(&words.Standing, &words.Bounds, &words.Documents, &words.Others, &omitted); err != nil {
		t.Fatalf("rank the texts that hold the words of %q and read those left past the bound: %v", parameters.Text, err)
	}
	if len(omitted) == 0 {
		t.Fatal("the word query returned no account of the texts left past its bound")
	}
	args := searchkit.SearchMeaningQueryArgumentsForTest(ctx, parameters, apitest.QueryVector(), identity)
	return append(args, words.Encoded()), omitted
}

func cutSearchAt(t *testing.T, database *store.Store, cut asof.Cut, identity, name string,
	rawByProject map[string]map[string]map[string]int, holdRanked bool, parameters searchkit.SearchParametersForTest) cutSearch {
	t.Helper()
	versions := store.TextVersions{Cut: cut.Time()}
	(*searchkit.SearchParametersVersionsForTest(&parameters)) = &versions
	statement, _ := searchkit.MeaningStatementAtACutForTest(parameters)
	query, scope := url.Values{"q": {(*searchkit.SearchParametersTextForTest(&parameters))}, "limit": {strconv.Itoa((*searchkit.SearchParametersLimitForTest(&parameters)))}}, searchkit.MeaningEveryProjectForTest
	if holdRanked {
		query.Del("limit")
	}
	if (*searchkit.SearchParametersProjectForTest(&parameters)) != "" {
		query.Set("project", (*searchkit.SearchParametersProjectForTest(&parameters)))
		scope = searchkit.MeaningOneProjectForTest
	}
	if (*searchkit.SearchParametersStatusForTest(&parameters)) != "" {
		query.Set("status", (*searchkit.SearchParametersStatusForTest(&parameters)))
	}
	if (*searchkit.SearchParametersSinceForTest(&parameters)) != nil {
		query.Set("updated_since", (*searchkit.SearchParametersSinceForTest(&parameters)).Format(time.RFC3339Nano))
	}
	live, err := asof.Bind(statement, cut)
	if err != nil {
		t.Fatalf("bind the head's statement of %s to the cut: %v", query.Encode(), err)
	}
	ranksFirst := searchkit.SearchParametersRanksFirstAtACutForTest(parameters)
	main, err := asof.Bind(cutMainMeaningQuery(t, versions, ranksFirst, scope), cut)
	if err != nil {
		t.Fatalf("bind main's statement of %s to the cut: %v", query.Encode(), err)
	}
	var args []any
	var omitted json.RawMessage
	if holdRanked && ranksFirst {
		args, omitted = cutRankedWordArguments(t, database, cut, parameters, identity)
	} else {
		args = searchMeaningArgumentsAtACut(t, database, cut, parameters, ranksFirst, identity)
	}
	search := cutSearch{name: name, query: query, pageSize: (*searchkit.SearchParametersLimitForTest(&parameters)),
		live: explaintest.Statement{SQL: live, Args: args}, main: explaintest.Statement{SQL: main, Args: args[:searchkit.SearchWordsParamForTest-1]},
		holdRanked: holdRanked, omitted: omitted}
	if _, found := rawByProject[(*searchkit.SearchParametersProjectForTest(&parameters))]; !found {
		done := searchWindowPhase(t, "raw-window-counts")
		rawByProject[(*searchkit.SearchParametersProjectForTest(&parameters))] = cutWalkRawCounts(t, database, cut, search.live)
		done()
	}
	search.raw = rawByProject[(*searchkit.SearchParametersProjectForTest(&parameters))]
	return search
}

func cutSearchHolds(t *testing.T, database *store.Store, cut asof.Cut, search cutSearch, label string) (map[string]cutWalkArm, []cutRoutedPage) {
	t.Helper()
	done := searchWindowPhase(t, "head-stages")
	subject := cutUnpaged(t, search.live)
	var headRanked, mainRanked string
	if search.holdRanked {
		headRanked, mainRanked = cutRankedRows, cutRankedRows
		if search.omitted != nil {
			subject.Args = append(slices.Clone(subject.Args), search.omitted)
			headRanked = cutRankedWithOmitted(len(subject.Args))
		}
	}
	head := cutSideReadOf(t, database, subject, headRanked)
	done()
	done = searchWindowPhase(t, "frozen-stages")
	main := cutSideReadOf(t, database, cutEveryRow(search.main), mainRanked)
	done()
	done = searchWindowPhase(t, "walk-comparison")
	arms := cutWalksHold(t, database, search.raw, search.main, head.sides, main.sides, label)
	for _, kind := range searchKindsAsked(searchkit.SearchMeaningUnindexedKindsForTest) {
		cutStageHolds(t, fmt.Sprintf("%s representative windows of the %s arm", label, kind),
			arms[kind].head.representativeRows(), arms[kind].main.representativeRows())
	}
	if search.holdRanked {
		cutStageHolds(t, label+" ranked", head.ranked, main.ranked)
		t.Logf("%s: compared %d ranked rows of the head's statement with %d of main's", label, len(head.ranked), len(main.ranked))
	}
	for at, stage := range cutStageReads {
		cutStageHolds(t, label+" "+stage.name, head.stages[at], main.stages[at])
	}
	done()
	pages := cutRoutedPages(t, database, search.routes, cut, search.live, main.rows, search.query, search.pageSize, label)
	for _, page := range pages {
		cutStageHolds(t, label+" "+page.stage, cutResponseRows(t, page.head), cutResponseRows(t, page.main))
		cutStageHolds(t, label+" "+page.stage+" "+contracts.DispatchAsOfAbsentHeader,
			[]string{page.absent}, []string{page.expectedAbsent})
	}
	whole, mainWhole := head.rows, main.rows
	if len(whole.Results) != whole.Reachable || len(mainWhole.Results) != mainWhole.Reachable {
		t.Errorf("%s: the reads of every reachable row gave %d results of %d reachable on the head's side and %d of %d on main's, not the full reachable sequence",
			label, len(whole.Results), whole.Reachable, len(mainWhole.Results), mainWhole.Reachable)
	}
	cutStageHolds(t, label+" full reachable sequence", cutResponseRows(t, whole), cutResponseRows(t, mainWhole))
	return arms, pages
}

type cutStageRead struct{ name, relation, order string }

const cutRankedRows = `(select kind, list, id, r, pos, window_id, covers, own, updated_at from ranked)`

func cutRankedWithOmitted(parameter int) string {
	// The earlier word query leaves keyword rows beyond its bound out of the
	// page's ranked relation and sends their IDs for the total count.
	return fmt.Sprintf(`(select kind, list, id, r, pos, window_id, covers, own, updated_at from ranked
  union all
  select o.kind, 'keyword' as list, o.id, o.r,
         row_number() over (partition by o.kind order by o.r desc, o.updated_at desc, o.id)
           + coalesce(kept.rows, 0) as pos,
         null::text, null::text[], false, o.updated_at
    from json_to_recordset($%d::json) as o(kind text, id text, r real, updated_at timestamptz)
    join text_others using (kind, id)
    left join (select kind, count(*) as rows from ranked where list = 'keyword' group by kind) kept using (kind))`, parameter)
}

var cutStageReads = []cutStageRead{
	{"legs", "(select kind, list, id, r, pos, window_id, covers, own, updated_at from legs)", "kind, list, pos, id"},
	{"legs_unique", "(select kind, id, covers, updated_at from legs_unique)", "kind, id"},
	{"fused", "(select kind, id, score, own_lead from fused)", "kind, id"},
	{"totals", "(select total, reachable from totals)", "total, reachable"},
}

type cutSideRead struct {
	sides  map[string]cutWalkSide
	stages [][]string
	ranked []string
	rows   displaymodel.SearchResponse
}

func cutSideReadOf(t *testing.T, database *store.Store, statement explaintest.Statement, ranked string) cutSideRead {
	t.Helper()
	kinds := searchKindsAsked(searchkit.SearchMeaningUnindexedKindsForTest)
	sql, selects := cutWalkArrays(t, statement.SQL, kinds)
	for _, stage := range cutStageReads {
		selects = append(selects, cutRelationSelect(stage.relation, stage.order))
	}
	if ranked != "" {
		selects = append(selects, cutRelationSelect(ranked, "kind, list, pos, id"))
	}
	arrays := make([]string, len(selects))
	for at, read := range selects {
		arrays[at] = "to_jsonb(array(" + read + "))"
	}
	const columnsEnd = "p.capped\n  from (\n"
	if strings.Count(sql, columnsEnd) != 1 {
		t.Fatalf("the meaning statement holds %d of the end of its final select's columns, %q, want 1: cutSideReadOf has nowhere to add its column",
			strings.Count(sql, columnsEnd), columnsEnd)
	}
	statement.SQL = strings.Replace(sql, columnsEnd, "p.capped,\n       case when row_number() over () = 1 then jsonb_build_array("+strings.Join(arrays, ", ")+
		") end\n  from (\n", 1)
	trailing := &cutTrailingRows{}
	read := cutSideRead{rows: cutScanResponse(t, database, statement, 0, trailing)}
	if len(trailing.kept) != 1 {
		t.Fatalf("%d rows of the meaning statement carried the walks and stages it reads, want 1", len(trailing.kept))
	}
	var columns [][]string
	if err := json.Unmarshal(trailing.kept[0], &columns); err != nil {
		t.Fatalf("read the walks and stages the meaning statement carried: %v", err)
	}
	if len(columns) != len(selects) {
		t.Fatalf("the meaning statement carried %d reads of its walks and stages, want %d", len(columns), len(selects))
	}
	walks := 2 * len(kinds)
	read.sides, read.stages = cutWalkSidesOf(t, kinds, columns[:walks]), columns[walks:]
	if ranked != "" {
		read.ranked = read.stages[len(cutStageReads)]
		read.stages = read.stages[:len(cutStageReads)]
	}
	return read
}

func cutReadArrays(t *testing.T, database *store.Store, statement explaintest.Statement, columns int) [][]string {
	t.Helper()
	read := make([][]string, columns)
	targets := make([]any, columns)
	for at := range read {
		targets[at] = &read[at]
	}
	rows := 0
	apitest.RunSearchStatement(t, t.Context(), database, statement.SQL, statement.Args, searchkit.SearchScanSettingsForTest((*searchkit.SearchMeaningScanForTest), time.Minute),
		func(row pgx.CollectableRow) error {
			rows++
			return row.Scan(targets...)
		})
	if rows != 1 {
		t.Fatalf("the statement that reads %d arrays gave %d rows, want 1", columns, rows)
	}
	for at := range read {
		if read[at] == nil {
			read[at] = []string{}
		}
	}
	return read
}

var cutReadsChangeEveries = []int{0, 20, 2}

type cutReadsCase struct {
	every int
	few   bool
}

func cutReadsCasesOf(every int) []cutReadsCase {
	return []cutReadsCase{{every: every}, {every: every, few: true}}
}

func (c cutReadsCase) reader() string {
	if c.few {
		return "few"
	}
	return "all"
}

func (c cutReadsCase) Name() string {
	return fmt.Sprintf("changed_1_in_%d/%s", c.every, c.reader())
}

func (c cutReadsCase) label() string {
	return fmt.Sprintf("changed=1/%d reader=%s", c.every, c.reader())
}

func cutReadsSchedule(t *testing.T, database *store.Store, keepMessage string, visit func(c cutReadsCase) bool) {
	t.Helper()
	for _, every := range cutReadsChangeEveries {
		if every > 0 {
			cutReadsChangeEvery(t, database, every, keepMessage)
		}
		for _, c := range cutReadsCasesOf(every) {
			if c.few {
				cutReadsFewItems(t, database, true)
			}
			if !visit(c) {
				return
			}
			if c.few {
				cutReadsFewItems(t, database, false)
			}
		}
	}
}

func cutReadsCaseChanges(t *testing.T, database *store.Store, c cutReadsCase, keepMessage string) {
	t.Helper()
	reached := false
	cutReadsSchedule(t, database, keepMessage, func(at cutReadsCase) bool {
		reached = at == c
		return !reached
	})
	if !reached {
		t.Fatalf("cutReadsSchedule holds no case %s", c.Name())
	}
}

func cutReadsChangeEvery(t *testing.T, database *store.Store, every int, keepMessage string) {
	t.Helper()
	done := searchWindowPhase(t, fmt.Sprintf("change-text-1-in-%d", every))
	if _, err := database.Pool.Exec(t.Context(), `
		update public.search_text_versions set body = body || ' (then)'
		where hashtext(id) % $1 = 0 and body not like '% (then)'
		  and not (kind = 'message' and id = $2)`, every, keepMessage); err != nil {
		t.Fatal(err)
	}
	done()
	defer searchWindowPhase(t, fmt.Sprintf("vacuum-text-1-in-%d", every))()
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, "vacuum analyze public.search_text_versions"); err != nil {
		t.Fatal(err)
	}
}

var (
	cutReadsNodeMarks       = []string{"graph_nodes_question_revisions_inserted", "graph_nodes_question_revisions_deleted"}
	cutReadsNodeMarksAlways = []string{
		"backlink_mark_graph_nodes_insert", "backlink_mark_graph_nodes_delete",
		"graph_nodes_scope_marks_insert", "graph_nodes_scope_marks_delete",
	}
)

func cutReadsWriteNodes(t *testing.T, database *store.Store, write func()) {
	t.Helper()
	done := searchWindowPhase(t, "disable-unread-marks")
	setTableTriggers(t, t.Context(), database, "graph_nodes", "disable", slices.Concat(cutReadsNodeMarks, cutReadsNodeMarksAlways)...)
	done()
	done = searchWindowPhase(t, "write-restricted-nodes")
	write()
	done()
	done = searchWindowPhase(t, "restore-unread-marks")
	setTableTriggers(t, t.Context(), database, "graph_nodes", "enable", cutReadsNodeMarks...)
	setTableTriggers(t, t.Context(), database, "graph_nodes", "enable always", cutReadsNodeMarksAlways...)
	done()
	defer searchWindowPhase(t, "vacuum-restricted-graph")()
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, "vacuum analyze public.graph_nodes"); err != nil {
		t.Fatal(err)
	}
}

func cutReadsFewItems(t *testing.T, database *store.Store, few bool) {
	t.Helper()
	if few {
		cutReadsShowOneItemIn(t, database, 10)
		return
	}
	cutReadsWriteNodes(t, database, func() {
		if _, err := database.Pool.Exec(t.Context(), `delete from graph_nodes where source_event = -7`); err != nil {
			t.Fatal(err)
		}
	})
}

func cutReadsShowOneItemIn(t *testing.T, database *store.Store, items int) {
	t.Helper()
	cutReadsWriteNodes(t, database, func() {
		for _, part := range []struct{ kind, from string }{
			{"issue", "select key as id from public.issues"},
			{"artifact", "select ref_key as id from public.artifacts"},
			{"comment", "select id::text from public.comments"},
			{"ask", "select id::text from public.asks"},
			{"message", "select id::text from public.messages"},
		} {
			if _, err := database.Pool.Exec(t.Context(), `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select $1, s.id, $1, case when hashtext('visibility:' || s.id) % $2 = 0 then 'project' else 'author' end,
			       'live', now(), '{"kind":"user","id":"carol"}'::jsonb, -7
			  from (`+part.from+`) s on conflict (kind, id) do nothing`, part.kind, items); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func cutWalkLimit(kind string) int {
	if kind == "issue" {
		return contracts.SearchKindDepth
	}
	return searchkit.SearchWindowCandidatesForTest
}

const (
	cutArgProject = 1
	cutArgLimit   = 2
	cutArgOffset  = 5
	cutArgDepth   = 6
	cutArgVector  = 8
	cutArgModel   = 10
)

const cutMeaningColumns = "kind, list, issue_key, owner_artifact_id, artifact_id, id, block_id, window_id, covers, " +
	"issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at, own, r"

func cutWalksHold(t *testing.T, database *store.Store, raw map[string]map[string]int, main explaintest.Statement, heads, mains map[string]cutWalkSide, label string) map[string]cutWalkArm {
	t.Helper()
	kinds := searchKindsAsked(searchkit.SearchMeaningUnindexedKindsForTest)
	arms := make(map[string]cutWalkArm, len(kinds))
	for _, kind := range kinds {
		arm := cutWalkArmOfSides(t, database, raw[kind], main, kind, heads[kind], mains[kind], nil)
		eligibility := "the raw counts, which no full list falls short of"
		if arm.unlimited != nil {
			eligibility = fmt.Sprintf("main's walk without its limit, %d windows", len(arm.unlimited))
		}
		t.Logf("%s: the %s arm keeps %d windows on the head's side and %d on main's, against the limit of %d; its eligible windows are counted from %s",
			label, kind, len(arm.head.rows), len(arm.main.rows), arm.limit, eligibility)
		for at, rows := range [...][]string{arm.head.rows, arm.main.rows} {
			breaks := cutWalkOrderBreaks(rows)
			t.Logf("%s: the %s arm's list on %s side breaks distance order at %d places: %q", label, kind, cutSides[at], len(breaks), breaks)
		}
		for _, problem := range cutWalkRules(kind, arm.limit, arm.head, arm.main) {
			t.Errorf("%s: %s", label, problem.text)
		}
		arms[kind] = arm
	}
	return arms
}

func cutWalkArmOfSides(t *testing.T, database *store.Store, raw map[string]int, main explaintest.Statement, kind string, head, mainSide cutWalkSide, unlimited []string) cutWalkArm {
	t.Helper()
	arm := cutWalkArm{kind: kind, limit: cutWalkLimit(kind), head: head, main: mainSide}
	eligible, unlimited := cutWalkEligible(t, database, main, kind, arm.limit, raw, unlimited, arm.head.rows, arm.main.rows)
	arm.head.eligible, arm.main.eligible, arm.unlimited = eligible, eligible, unlimited
	return arm
}

func cutWalkSides(t *testing.T, database *store.Store, statement explaintest.Statement, kinds []string) map[string]cutWalkSide {
	t.Helper()
	var arrays []string
	statement.SQL, arrays = cutWalkArrays(t, statement.SQL, kinds)
	for at, array := range arrays {
		arrays[at] = "array(" + array + ")"
	}
	return cutWalkSidesOf(t, kinds, cutReadArrays(t, database, cutReading(t, statement, "select "+strings.Join(arrays, ", ")), len(arrays)))
}

func cutWalkArrays(t *testing.T, sql string, kinds []string) (readied string, selects []string) {
	t.Helper()
	selects = make([]string, 0, 2*len(kinds))
	for _, kind := range kinds {
		var walk string
		sql, walk = cutWalkRead(t, sql, kind)
		selects = append(selects, walk, cutWalkRepresentativesOf(kind))
	}
	return sql, selects
}

func cutWalkSidesOf(t *testing.T, kinds []string, read [][]string) map[string]cutWalkSide {
	t.Helper()
	sides := make(map[string]cutWalkSide, len(kinds))
	for at, kind := range kinds {
		sides[kind] = cutWalkSide{rows: cutWalkDistancesRead(t, kind, read[2*at]), representatives: cutWalkByOwner(t, kind, read[2*at+1])}
	}
	return sides
}

func cutWalkWindows(t *testing.T, database *store.Store, statement explaintest.Statement, kind string) []string {
	t.Helper()
	var walk string
	statement.SQL, walk = cutWalkRead(t, statement.SQL, kind)
	return cutWalkDistancesRead(t, kind, cutReadStrings(t, database, cutReading(t, statement, walk)))
}

func cutWalkRead(t *testing.T, sql, kind string) (readied, walk string) {
	t.Helper()
	columns, from := "window_id || ':' || covers::text || ':' || distance::text", "meaning_"+kind+"_candidates"
	if kind == "issue" {
		columns = "id || ':' || distance::text"
	}
	if strings.Contains(sql, cutWalkOpener(kind)) {
		sql, from = cutWalkHoisted(t, sql, kind), "meaning_"+kind+"_walk"
	}
	return sql, "select " + columns + " from " + from
}

func cutWalkDistancesRead(t *testing.T, kind string, rows []string) []string {
	t.Helper()
	for _, row := range rows {
		if _, distance := cutWalkWindow(row); distance == "" {
			t.Fatalf("the %s arm's walk gave the row %q, with no distance", kind, row)
		} else if _, err := strconv.ParseFloat(distance, 64); err != nil {
			t.Fatalf("the %s arm's walk gave the row %q, whose distance does not read: %v", kind, row, err)
		}
	}
	return rows
}

func cutWalkOpener(kind string) string {
	return "meaning_" + kind + "_candidates as (\n  with meaning_" + kind + "_walk as materialized ("
}

func cutWalkTest(kind string) string {
	return "x.kind = '" + searchMeaningArmKinds[kind] + "' and x.embedding is not null"
}

func cutWalkHoisted(t *testing.T, sql, kind string) string {
	t.Helper()
	candidates, walk, issues := "meaning_"+kind+"_candidates", "meaning_"+kind+"_walk", "meaning_"+kind+"_issues"
	opener := cutWalkOpener(kind)
	closer := "\n  ),\n  " + issues + " as materialized ("
	if strings.Count(sql, opener) != 1 || strings.Count(sql, closer) != 1 {
		t.Fatalf("the meaning statement no longer holds %s as a member of %s's own WITH list", walk, candidates)
	}
	sql = strings.Replace(sql, opener, walk+" as materialized (", 1)
	return strings.Replace(sql, closer, "\n  ),\n  "+candidates+" as (\n  with "+issues+" as materialized (", 1)
}

func cutWalkRepresentativesOf(kind string) string {
	return cutRelationSelect("(select kind, id, window_id, covers, r from meaning_"+kind+" m("+cutMeaningColumns+"))", "id")
}

func cutWalkByOwner(t *testing.T, kind string, rows []string) map[string]string {
	t.Helper()
	byOwner := make(map[string]string, len(rows))
	for _, row := range rows {
		var representative struct {
			ID       string  `json:"id"`
			WindowID *string `json:"window_id"`
		}
		if err := json.Unmarshal([]byte(row), &representative); err != nil {
			t.Fatalf("read the %s arm's representative window %s: %v", kind, row, err)
		}
		owner := representative.ID
		if representative.WindowID != nil {
			owner = cutWalkOwner(*representative.WindowID)
		}
		if held, repeated := byOwner[owner]; repeated {
			t.Fatalf("the %s arm gives %s two representative windows: %s and %s", kind, owner, held, row)
		}
		byOwner[owner] = row
	}
	return byOwner
}

func cutWalkRawCounts(t *testing.T, database *store.Store, cut asof.Cut, statement explaintest.Statement) map[string]map[string]int {
	t.Helper()
	kinds := searchKindsAsked(searchkit.SearchMeaningUnindexedKindsForTest)
	arms := make(map[string]string, len(kinds))
	windowKinds := make([]string, 0, len(kinds))
	for _, arm := range kinds {
		window := searchMeaningArmKinds[arm]
		arms[window] = arm
		windowKinds = append(windowKinds, window)
	}
	rows, err := database.Pool.Query(t.Context(), `select kind, (embedding <=> $1::vector)::text, count(*)
		from public.embeddings
		where kind = any($2) and embedding is not null and model = $3 and embedded_at <= $4 and ($5 = '' or project_key = $5)
		group by 1, 2`,
		statement.Args[cutArgVector], windowKinds, statement.Args[cutArgModel], cut.Time(), statement.Args[cutArgProject])
	if err != nil {
		t.Fatalf("count the windows of each distance: %v", err)
	}
	defer rows.Close()
	counts := make(map[string]map[string]int, len(arms))
	for rows.Next() {
		var kind, distance string
		var count int
		if err := rows.Scan(&kind, &distance, &count); err != nil {
			t.Fatalf("scan the windows of each distance: %v", err)
		}
		if counts[arms[kind]] == nil {
			counts[arms[kind]] = make(map[string]int)
		}
		counts[arms[kind]][distance] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the windows of each distance: %v", err)
	}
	return counts
}

func cutWalkEligible(t *testing.T, database *store.Store, main explaintest.Statement, kind string, limit int, raw map[string]int, unlimited []string, sides ...[]string) (map[string]int, []string) {
	t.Helper()
	kept := make([]map[string]int, len(sides))
	distances := make(map[string]bool)
	for at, rows := range sides {
		kept[at] = cutWalkDistances(rows)
		for distance := range kept[at] {
			distances[distance] = true
		}
	}
	for at, rows := range sides {
		if len(rows) != limit {
			continue
		}
		for distance := range distances {
			if raw[distance] > kept[at][distance] {
				if unlimited == nil {
					unlimited = cutWalkWindows(t, database, cutWalkUnlimited(t, main, kind), kind)
				}
				return cutWalkDistances(unlimited), unlimited
			}
		}
	}
	return raw, nil
}

func cutWalkUnlimited(t *testing.T, main explaintest.Statement, kind string) explaintest.Statement {
	t.Helper()
	walk := cutWalkTest(kind)
	limit := *searchkit.SearchWindowLimitForTest()
	if kind == "issue" {
		limit = "limit $7"
	}
	start := strings.Index(main.SQL, walk)
	if start < 0 || strings.Count(main.SQL, walk) != 1 {
		t.Fatalf("main's statement holds %d walks of the %s arm, want 1", strings.Count(main.SQL, walk), kind)
	}
	end := strings.Index(main.SQL[start:], "\n       "+limit+"\n    ) w")
	if end < 0 {
		t.Fatalf("main's walk of the %s arm ends in no %s", kind, limit)
	}
	end += start + len("\n       ")
	main.SQL = main.SQL[:end] + main.SQL[end+len(limit):]
	return main
}

const cutPageSelect = "\nselect p.total,"

func cutReading(t *testing.T, statement explaintest.Statement, final string) explaintest.Statement {
	t.Helper()
	boundary := strings.Index(statement.SQL, cutPageSelect)
	if boundary < 0 {
		t.Fatal("the meaning statement has no final page select")
	}
	statement.SQL = statement.SQL[:boundary] + ", unused_page as (" + statement.SQL[boundary:] + ")\n" + final
	return statement
}

func cutReadStrings(t *testing.T, database *store.Store, statement explaintest.Statement) []string {
	t.Helper()
	read := []string{}
	apitest.RunSearchStatement(t, t.Context(), database, statement.SQL, statement.Args, searchkit.SearchScanSettingsForTest((*searchkit.SearchMeaningScanForTest), time.Minute),
		func(row pgx.CollectableRow) error {
			value, err := pgx.RowTo[string](row)
			if err != nil {
				return err
			}
			read = append(read, value)
			return nil
		})
	return read
}

func cutRelationSelect(relation, order string) string {
	return "select to_jsonb(cut_row)::text from " + relation + " cut_row order by " + order
}

const cutSearchRoute = "GET /api/v1/search/results"

type cutRoutedPage struct {
	stage                  string
	head, main             displaymodel.SearchResponse
	absent, expectedAbsent string
}

const cutRoutedStatementBound = 66 * time.Second

func cutRoutedPageCheck(offset int) func(displaymodel.SearchResponse) string {
	return func(answer displaymodel.SearchResponse) string {
		if answer.Degraded != "" {
			return fmt.Sprintf("answered degraded %q: the routed page ran no undegraded meaning statement", answer.Degraded)
		}
		if offset == 0 && len(answer.Results) == 0 {
			return "answered no results: the fixture's positive vectors give real hits above the unchanged similarity floor"
		}
		return ""
	}
}

func cutControlDegradedPage(t *testing.T, database *store.Store, embedder *apitest.FakeEmbedder, cut asof.Cut, search cutSearch, label string) {
	t.Helper()
	statements := &apitest.StatementCounter{}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: database, Tracer: statements, Embedder: embedder, CutStatementBound: 2 * apitest.PastTheRun,
	})
	(*api.ServerSearchCutKeywordBudgetForTest(served)) = apitest.PastTheRun
	served.MeaningStatementBound = 100 * time.Millisecond
	release := apitest.HoldMeaningStatements(t, database)
	defer release()
	target := testserver.WithAsOf(t, "/api/v1/search/results?"+search.query.Encode(), cut)
	var answer displaymodel.SearchResponse
	routed := searchStatementSent(t, statements, handler, target, cut.String(), "meaning statements",
		func(sql string) bool { return strings.Contains(sql, "meaning_message_candidates") },
		func(answered displaymodel.SearchResponse) string {
			answer = answered
			return ""
		})
	if answer.Degraded != contracts.SearchDegradedMeaningTimeout {
		t.Fatalf("%s control routed page at offset 0: answered degraded %q, want %q", label, answer.Degraded, contracts.SearchDegradedMeaningTimeout)
	}
	problem := cutRoutedPageCheck(0)(answer)
	if !strings.Contains(problem, contracts.SearchDegradedMeaningTimeout) {
		t.Fatalf("%s control routed page at offset 0: cutRoutedPageCheck = %q, want it to report %q", label, problem, contracts.SearchDegradedMeaningTimeout)
	}
	t.Logf("%s control routed page at offset 0: cutRoutedPageCheck found %s", label, problem)
	cutRoutedStatement(t, routed, search.live, 0, label+" control routed page at offset 0")
}

func cutRoutedPages(t *testing.T, database *store.Store, routes cutServer, cut asof.Cut, live explaintest.Statement, mainRows displaymodel.SearchResponse, query url.Values, pageSize int, label string) []cutRoutedPage {
	t.Helper()
	defer searchWindowPhase(t, "routed-pages")()
	capture := &cutCapture{handler: routes.handler}
	var pages []cutRoutedPage
	for offset := 0; ; offset += pageSize {
		done := searchWindowPhase(t, fmt.Sprintf("routed-page-%d", offset))
		paged := maps.Clone(query)
		if offset > 0 {
			paged.Set("offset", strconv.Itoa(offset))
		}
		page := cutRoutedPage{stage: fmt.Sprintf("routed page at offset %d", offset)}
		capture.last = nil
		routes.scans.reset()
		target := testserver.WithAsOf(t, "/api/v1/search/results?"+paged.Encode(), cut)
		routed := searchStatementSent(t, routes.statements, capture, target, cut.String(), "meaning statements",
			func(sql string) bool { return strings.Contains(sql, "meaning_message_candidates") },
			cutRoutedPageCheck(offset))
		if capture.last == nil {
			t.Fatalf("%s %s: the routed answer was not recorded", label, page.stage)
		}
		cutRoutedStatement(t, routed, live, offset, label+" "+page.stage)
		answered := apitest.DecodeBody[displaymodel.SearchResponse](t, capture.last)
		cutHitsVisible(t, database, answered.Results, routed.Args[searchkit.SearchMeaningSeenParamForTest-1], label+" "+page.stage)
		page.head = routes.scans.one(t, label+" "+page.stage)
		page.main = cutPageOf(mainRows, offset, pageSize)
		page.absent = capture.last.Header().Get(contracts.DispatchAsOfAbsentHeader)
		page.expectedAbsent = cutExpectedAbsent(t, routes.served, cut, page.main)
		if strings.Contains(routed.SQL, "::json->'standing'") {
			requireSameAnswerOnTwoConnections(t, routes.served, routes.handler, routes.statements, target, capture.last)
		}
		if !slices.Equal(cutIdentities(answered), cutIdentities(page.head)) || answered.Total != page.head.Total || answered.Reachable != page.head.Reachable {
			t.Errorf("%s %s: the rows the routed statement answered give %q, total %d, reachable %d, not the routed answer's %q, total %d, reachable %d",
				label, page.stage, cutIdentities(page.head), page.head.Total, page.head.Reachable, cutIdentities(answered), answered.Total, answered.Reachable)
		}
		pages = append(pages, page)
		done()
		if offset+pageSize >= max(page.head.Reachable, page.main.Reachable) {
			return pages
		}
	}
}

func cutEveryRow(statement explaintest.Statement) explaintest.Statement {
	statement.Args = slices.Clone(statement.Args)
	statement.Args[cutArgLimit], statement.Args[cutArgOffset] = math.MaxInt32, 0
	return statement
}

func cutPageOf(rows displaymodel.SearchResponse, offset, pageSize int) displaymodel.SearchResponse {
	from, to := min(offset, len(rows.Results)), min(offset+pageSize, len(rows.Results))
	rows.Results, rows.Offset = rows.Results[from:to:to], offset
	return rows
}

type cutCapture struct {
	handler http.Handler
	last    *httptest.ResponseRecorder
}

func (c *cutCapture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.handler.ServeHTTP(w, r)
	c.last, _ = w.(*httptest.ResponseRecorder)
}

func cutRoutedStatement(t *testing.T, routed, live explaintest.Statement, offset int, label string) {
	t.Helper()
	if len(routed.Args) != len(live.Args) {
		t.Fatalf("%s: the route sent %d arguments, the head's statement takes %d", label, len(routed.Args), len(live.Args))
	}
	if routed.SQL != live.SQL {
		first := 0
		for first < len(routed.SQL) && first < len(live.SQL) && routed.SQL[first] == live.SQL[first] {
			first++
		}
		around := func(sql string) string { return sql[max(0, first-120):min(len(sql), first+120)] }
		t.Errorf("%s: the route sent other SQL than the head's statement, %d bytes against %d, first apart at byte %d: the route's %q, the head's %q",
			label, len(routed.SQL), len(live.SQL), first, around(routed.SQL), around(live.SQL))
	}
	expected := slices.Clone(live.Args)
	expected[cutArgOffset] = offset
	for at := range expected {
		if at == searchkit.SearchWordsParamForTest-1 {
			if sent, taken := cutWordsRead(t, routed.Args[at]), cutWordsRead(t, expected[at]); !slices.Equal(sent, taken) {
				t.Errorf("%s: the route ranked the words' texts as %v, the head's statement takes %v", label, sent, taken)
			}
			continue
		}
		if !reflect.DeepEqual(routed.Args[at], expected[at]) {
			t.Errorf("%s: the route sent $%d as %#v, the head's statement takes %#v", label, at+1, routed.Args[at], expected[at])
		}
	}
}

func cutWordsRead(t *testing.T, words any) []string {
	t.Helper()
	var held map[string][]json.RawMessage
	if err := json.Unmarshal(words.(json.RawMessage), &held); err != nil {
		t.Fatalf("decode the texts that hold the words: %v", err)
	}
	var rows []string
	for name, group := range held {
		for _, row := range group {
			if name != "others" {
				rows = append(rows, name+" "+string(row))
				continue
			}
			for _, id := range cutOthersRead(t, row).ids {
				rows = append(rows, name+" "+id)
			}
		}
	}
	slices.Sort(rows)
	return rows
}

type cutOthers struct {
	kind string
	ids  []string
}

func cutOthersRead(t *testing.T, group json.RawMessage) cutOthers {
	t.Helper()
	var held struct{ Kind, IDs string }
	if err := json.Unmarshal(group, &held); err != nil {
		t.Fatalf("decode the texts that stay out of the page: %v", err)
	}
	return cutOthers{kind: held.Kind, ids: strings.Fields(held.IDs)}
}

func cutExpectedAbsent(t *testing.T, served *api.ServerForTest, cut asof.Cut, page displaymodel.SearchResponse) string {
	t.Helper()
	answer := core.NewPastAnswerForTest(core.PastAnswerFieldsForTest{ResponseWriter: httptest.NewRecorder(), Route: cutSearchRoute, Absent: testserver.DeclaredAbsent(cutSearchRoute), Cut: cut, Misnamed: requestkit.MisnamedAbsentForTest})
	ctx := asof.WithLeaver(asof.WithCut(t.Context(), cut), core.PastAnswerLeaveFuncForTest(answer))
	if err := searchkit.ServerSearchAsksAtTheCutForTest(served.Server, ctx, api.ServerDepsForTest(served).Store.Pool, page.Results, searchkit.PageItemsAsksForTest(page.Results), false); err != nil {
		t.Fatalf("searchAsksAtTheCut over main's page: %v", err)
	}
	answer.WriteHeader(http.StatusOK)
	return answer.Header().Get(contracts.DispatchAsOfAbsentHeader)
}

func cutReadResponse(t *testing.T, database *store.Store, statement explaintest.Statement, offset int) displaymodel.SearchResponse {
	t.Helper()
	return cutScanResponse(t, database, statement, offset, nil)
}

func cutScanResponse(t *testing.T, database *store.Store, statement explaintest.Statement, offset int, trailing *cutTrailingRows) displaymodel.SearchResponse {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, setting := range searchkit.SearchScanSettingsForTest((*searchkit.SearchMeaningScanForTest), time.Minute) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := tx.Query(ctx, statement.SQL, statement.Args...)
	if err != nil {
		t.Fatalf("run the meaning statement: %v", err)
	}
	defer rows.Close()
	scanned := rows
	if trailing != nil {
		trailing.Rows = rows
		scanned = trailing
	}
	response, err := searchkit.ScanSearchRowsForTest(scanned, searchAtCutQuery, searchkit.SearchDefaultLimitForTest, offset, false)
	if err != nil {
		t.Fatalf("scan the meaning statement's rows: %v", err)
	}
	return response
}

type cutTrailingRows struct {
	pgx.Rows
	kept [][]byte
}

func (r *cutTrailingRows) Scan(dest ...any) error {
	var last []byte
	if err := r.Rows.Scan(append(dest, &last)...); err != nil {
		return err
	}
	if last != nil {
		r.kept = append(r.kept, last)
	}
	return nil
}

func cutResponseRows(t *testing.T, response displaymodel.SearchResponse) []string {
	t.Helper()
	rows := make([]string, 0, len(response.Results)+1)
	for at, result := range response.Results {
		rows = append(rows, apitest.AsJSON(t, map[string]any{
			"position": at + 1, "rank_bits": fmt.Sprintf("%016x", math.Float64bits(result.Rank)), "result": result,
		}))
	}
	return append(rows, fmt.Sprintf("total %d, reachable %d", response.Total, response.Reachable))
}

func cutIdentities(response displaymodel.SearchResponse) []string {
	identities := make([]string, len(response.Results))
	for at, result := range response.Results {
		identities[at] = fmt.Sprintf("%s:%s:%016x", result.Kind, result.ID, math.Float64bits(result.Rank))
	}
	return identities
}

func cutHitsVisible(t *testing.T, database *store.Store, results []displaymodel.SearchResult, actor any, label string) {
	t.Helper()
	byKind := make(map[string][]string)
	for _, result := range results {
		byKind[result.Kind] = append(byKind[result.Kind], result.ID)
	}
	for _, resultKind := range slices.Sorted(maps.Keys(byKind)) {
		kind, address := resultKind, "hit.id"
		if kind == "document" {
			kind, address = "artifact", "(select ref_key from public.artifacts where id = hit.id::uuid)"
		}
		ids := byKind[resultKind]
		sql := "select hit.id, " + refs.VisibleKind(kind, address, "$2") +
			" from unnest($1::text[]) with ordinality as hit(id, n) order by hit.n"
		rows, err := database.Pool.Query(t.Context(), sql, ids, actor)
		if err != nil {
			t.Fatalf("read visibility of %s hits: %v", resultKind, err)
		}
		var id string
		var visible bool
		count, err := pgx.ForEachRow(rows, []any{&id, &visible}, func() error {
			if !visible {
				t.Errorf("%s: returned the hidden %s %s", label, resultKind, id)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("read visibility of %s hits: %v", resultKind, err)
		}
		if count.RowsAffected() != int64(len(ids)) {
			t.Fatalf("read visibility of %d %s hits, want %d", count.RowsAffected(), resultKind, len(ids))
		}
	}
}

func cutUnpaged(t *testing.T, statement explaintest.Statement) explaintest.Statement {
	t.Helper()
	boundary := strings.Index(statement.SQL, cutPageSelect)
	if boundary < 0 || strings.Count(statement.SQL[boundary:], "(page r left join") != 1 {
		t.Fatal("the meaning statement's page and tail no longer have the shape cutUnpaged reads")
	}
	shown := strings.Replace(searchkit.SearchAsOfShownForTest, "\npage as (", "\nunpaged_page as (", 1)
	shown = strings.ReplaceAll(shown, searchkit.SearchAsOfRankedPageForTest, "unpaged_ranked")
	statement.SQL = statement.SQL[:boundary] + `,
unpaged_ranked as (
  select l.*, f.score, f.own_lead
    from legs_unique l join fused f using (kind, id)
)` + shown + strings.Replace(statement.SQL[boundary:], "(page r left join", "(unpaged_page r left join", 1)
	return statement
}

func seedCutIssueWalk(t *testing.T, database *store.Store, embedder *apitest.FakeEmbedder, project string) {
	t.Helper()
	var last, windows int
	if err := database.Pool.QueryRow(t.Context(), `select
		(select max(number) from public.issues where project_key = $1),
		(select count(*) from public.embeddings where kind = 'issue' and project_key = $1
		   and model = $2 and embedding is not null and embedded_at is not null)`, project, embedder.Identity()).Scan(&last, &windows); err != nil {
		t.Fatalf("read the issue walk's input in %s: %v", project, err)
	}
	added := cutWalkLimit("issue") + 1 - windows
	if added <= 0 {
		return
	}
	const title = "Another issue in the search project"
	apitest.SeedExec(t, database, "extra issues for the cut walk", `
		with extra as (
			insert into public.issues (key, project_key, number, title, created_by, rank)
			select $1 || '-' || n, $1, n, $4, '{"kind":"user","id":"alice"}', 'V' || n
			  from generate_series($2::int, $3::int) n
			returning key, number, title, created_by, rank, created_at, updated_at
		)
		insert into public.events (issue_key, seq, type, actor, payload, notify, created_at, published_at)
		select key, 1, 'issue.created', created_by,
		       jsonb_build_object('key', key, 'number', number, 'project', $1, 'title', title, 'status', 'triage',
		                          'rank', rank, 'created_at', created_at, 'updated_at', updated_at),
		       false, created_at, created_at
		  from extra`, project, last+1, last+added, title)
	vectors := make([]string, added)
	for at := range vectors {
		vectors[at] = embed.Literal(apitest.AngledVector(0.1+0.1*float64(at)/float64(added), 2))
	}
	apitest.SeedExec(t, database, "extra issue windows for the cut walk", `
		insert into public.embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, project_key)
		select 'issue', $1 || '-' || ($2::int + n), $3, md5($3), md5($3), $4, v::vector, now(), $1
		  from unnest($5::text[]) with ordinality as windows(v, n)
		on conflict (kind, id) do update set
			text_snapshot = excluded.text_snapshot, content_hash = excluded.content_hash,
			embedded_hash = excluded.embedded_hash, model = excluded.model, embedding = excluded.embedding,
			embedded_at = excluded.embedded_at, project_key = excluded.project_key`,
		project, last, title, embedder.Identity(), vectors)
	t.Logf("seeded %d issue windows above the existing %d", added, windows)
}

func seedCutAskWalk(t *testing.T, database *store.Store, embedder *apitest.FakeEmbedder, project, ask string) {
	t.Helper()
	owner := refs.ItemAsk.WindowOwnerKey(ask)
	var windows int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from public.embeddings
		where kind = 'ask_part' and project_key = $1 and model = $2 and embedding is not null and embedded_at is not null`,
		project, embedder.Identity()).Scan(&windows); err != nil {
		t.Fatalf("read the ask walk's input in %s: %v", project, err)
	}
	added := cutWalkLimit("ask") + 1 - windows
	apitest.SeedExec(t, database, "extra ask windows for the cut walk", `
		insert into public.embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
		select src.kind, $1 || '#tail' || n, src.text_snapshot, src.content_hash, src.embedded_hash, src.model,
		       $2::vector, now(), src.covers, src.project_key
		  from public.embeddings src cross join generate_series(1, $3::int) n
		 where src.kind = 'ask_part' and src.id = $1 || '#c1'`,
		owner, embed.Literal(apitest.AngledVector(0.2, 2)), added)
	t.Logf("seeded %d ask windows above the existing %d", max(0, added), windows)
}

func cutReadsCrossingFixture(t *testing.T, database *store.Store, handler http.Handler, embedder *apitest.FakeEmbedder, project string, every int, cutNow func() asof.Cut) (asof.Cut, string) {
	t.Helper()
	if every > 0 {
		seedCutChangedMessageWindows(t, database, embedder, project, every)
	} else {
		seedCutMessageWindows(t, database, embedder, "00000000-0000-0000-0000-000000000000", project, []string{"b1"}, 20, 0.9995)
	}
	ctx := t.Context()
	var issue string
	if err := database.Pool.QueryRow(ctx, `select key from public.issues where project_key = $1 order by key limit 1`, project).Scan(&issue); err != nil {
		t.Fatalf("read the first issue of %s: %v", project, err)
	}
	message := apitest.CreateIssueMessage(t, handler, issue, map[string]any{"body": "First wibbleflorp passage.\n\nSecond wibbleflorp passage."}, "alice")
	blockRows, err := database.Pool.Query(ctx, `select block_id from public.message_blocks where message_id = $1::uuid order by block_id`, message.ID)
	if err != nil {
		t.Fatalf("read the blocks of message %s: %v", message.ID, err)
	}
	blocks, err := pgx.CollectRows(blockRows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("collect the blocks of message %s: %v", message.ID, err)
	}
	if len(blocks) < 2 {
		t.Fatalf("message %s of two paragraphs has %d blocks, want 2: its windows cover real blocks", message.ID, len(blocks))
	}
	seedCutMessageWindows(t, database, embedder, message.ID, project, blocks[:2], searchkit.SearchWindowCandidatesForTest+3, 0.999)
	var rows, exact int
	if err := database.Pool.QueryRow(ctx, `select count(*),
		count(*) filter (where covers = array[case when substring(id from '#c([0-9]+)$')::int % 2 = 0 then $2::text else $3::text end])
		from public.embeddings where kind = 'message_block' and id like $1`,
		"message/"+message.ID+"#c%", blocks[0], blocks[1]).Scan(&rows, &exact); err != nil {
		t.Fatalf("check the windows of message %s: %v", message.ID, err)
	}
	if rows != searchkit.SearchWindowCandidatesForTest+3 || exact != rows {
		t.Fatalf("message %s has %d windows, %d with the original alternating block covers; want %d", message.ID, rows, exact, searchkit.SearchWindowCandidatesForTest+3)
	}
	cut := cutNow()
	t.Logf("one_message_crosses_cap: message %s holds %d windows at a cosine of 0.999, against the window limit of %d, covering its blocks %q; the cut is %s",
		message.ID, searchkit.SearchWindowCandidatesForTest+3, searchkit.SearchWindowCandidatesForTest, blocks, cut)
	return cut, message.ID
}

func seedCutChangedMessageWindows(t *testing.T, database *store.Store, embedder *apitest.FakeEmbedder, project string, every int) {
	t.Helper()
	var message, block string
	if err := database.Pool.QueryRow(t.Context(), `
		select split_part(substr(id, 9), '#', 1), covers[1]
		  from public.embeddings
		 where kind = 'message_block' and project_key = $1
		   and hashtext(split_part(substr(id, 9), '#', 1)) % $2 = 0
		 order by id limit 1`, project, every).Scan(&message, &block); err != nil {
		t.Fatalf("find a message whose version will change in the one-in-%d case: %v", every, err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('message', $1, 'message', 'project', 'live', now(), '{"kind":"user","id":"carol"}', -7)
		on conflict (kind, id) do nothing`, message); err != nil {
		t.Fatalf("keep changed message %s visible to the few-reader case: %v", message, err)
	}
	seedCutMessageWindows(t, database, embedder, message, project, []string{block}, 20, 0.9995)
}

func seedCutMessageWindows(t *testing.T, database *store.Store, embedder *apitest.FakeEmbedder, message, project string, blocks []string, count int, similarity float64) {
	t.Helper()
	owner := refs.ItemMessage.WindowOwnerKey(message)
	if err := storetest.WithoutStatementTimeout(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
			select 'message_block', $1 || '#c' || n, 'another window of one item',
			       md5(n::text), md5(n::text), $2, $3::vector, now(), array[($4::text[])[1 + n % cardinality($4::text[])]], $5
			  from generate_series(1, $6) n`, owner, embedder.Identity(), embed.Literal(apitest.AngledVector(similarity, 2)), blocks, project, count)
		return err
	}); err != nil {
		t.Fatalf("write %d windows of message %s: %v", count, message, err)
	}
}

func cutReadsDocumentAsk(t *testing.T, database *store.Store, handler http.Handler, served *api.ServerForTest, embedder *apitest.FakeEmbedder, project string) string {
	t.Helper()
	document := testserver.CreateProjectDocument(t, handler, project, "Reef notes", "# Reef notes\n\nThe passages of the reef.\n")
	asked := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks",
		map[string]any{"question": "Which passage do the notes chart?"}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask on the document %s of %s: status=%d body=%s", document.ID, project, asked.Code, asked.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, asked).ID
	testserver.AwaitBackgroundWrites(t, served)
	testserver.SafeHorizon(t, served)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
		values ('ask_part', $1, 'the window of an ask of no issue', md5($1), md5($1), $2, $3::vector, now(), array['b1'], $4)`,
		refs.ItemAsk.WindowOwnerKey(ask)+"#c1", embedder.Identity(), embed.Literal(apitest.AngledVector(0.98, 2)), project); err != nil {
		t.Fatalf("write the window of the ask %s on the document %s: %v", ask, document.ID, err)
	}
	return ask
}

var cutSides = [...]string{"the head's", "main's"}

func cutSidesKeep(head, main []string, owner string) [len(cutSides)]bool {
	var kept [len(cutSides)]bool
	for at, rows := range [...][]string{head, main} {
		kept[at] = slices.ContainsFunc(rows, func(row string) bool { return cutWalkOwner(row) == owner })
	}
	return kept
}

func cutKeepsDocumentAsk(t *testing.T, arm cutWalkArm, ask, label string) {
	t.Helper()
	for at, kept := range cutSidesKeep(arm.head.rows, arm.main.rows, refs.ItemAsk.WindowOwnerKey(ask)) {
		if !kept {
			t.Errorf("%s: the ask arm's walk on %s side keeps no window of the ask %s, which has no issue and is on a document of the project searched",
				label, cutSides[at], ask)
		}
	}
}

type cutEventlessIssue struct {
	issue, message, noBlock, blockHere, blockElsewhere, otherIssue, otherAsk string
}

func cutReadsEventlessIssue(t *testing.T, database *store.Store, handler http.Handler, served *api.ServerForTest, embedder *apitest.FakeEmbedder, project string) cutEventlessIssue {
	t.Helper()
	ctx := t.Context()
	var other string
	if err := database.Pool.QueryRow(ctx, `select key from public.projects where key <> $1 order by key limit 1`, project).Scan(&other); err != nil {
		t.Fatalf("read a project other than %s: %v", project, err)
	}
	eventless := func(project, title string) string {
		var key string
		if err := database.Pool.QueryRow(ctx, `
			insert into public.issues (key, project_key, number, title, created_by, created_at, updated_at, rank)
			select $1::text || '-' || seeded.number, $1, seeded.number, $2, '{"kind":"user","id":"alice"}'::jsonb,
			       now(), now() + interval '1 day', lpad(seeded.number::text, 20, '0')
			  from (select coalesce(max(number), 0) + 1 as number from public.issues where project_key = $1) seeded
			returning key`, project, title).Scan(&key); err != nil {
			t.Fatalf("insert an issue row of %s with no event: %v", project, err)
		}
		return key
	}
	row := cutEventlessIssue{issue: eventless(project, "Chart the shoal before the survey"), otherIssue: eventless(other, "Chart the reef from the lagoon")}
	here := testserver.CreateProjectDocument(t, handler, project, "Shoal notes", "# Shoal notes\n\nThe soundings of the shoal.\n").ID
	var elsewhere string
	if err := database.Pool.QueryRow(ctx, `
		insert into public.artifacts (project_key, slug, name, kind, is_primary, created_by)
		values ($1, 'lagoon-notes', 'Lagoon notes', 'doc', false, '{"kind":"user","id":"alice"}'::jsonb)
		returning id::text`, other).Scan(&elsewhere); err != nil {
		t.Fatalf("insert a document of %s: %v", other, err)
	}
	row.message = apitest.CreateIssueMessage(t, handler, row.issue, map[string]any{"body": "The soundings of the shoal came back."}, "alice").ID
	ask := func(issue, question string) string {
		asked := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": question}, "alice")
		if asked.Code != http.StatusCreated {
			t.Fatalf("ask on the issue %s: status=%d body=%s", issue, asked.Code, asked.Body.String())
		}
		return apitest.DecodeBody[model.Ask](t, asked).ID
	}
	row.noBlock = ask(row.issue, "Which sounding do we trust?")
	row.blockHere = ask(row.issue, "Which chart holds the shoal?")
	row.blockElsewhere = ask(row.issue, "Which chart holds the lagoon?")
	row.otherAsk = ask(row.otherIssue, "Which chart holds the reef?")
	for _, block := range []struct{ ask, id, document string }{
		{row.blockHere, "shoal-chart", here}, {row.blockElsewhere, "lagoon-chart", elsewhere}, {row.otherAsk, "reef-chart", here},
	} {
		facts.ExecItems(t, database.Pool, `update public.asks set block_id = $2, block_artifact_id = $3::uuid where id = $1::uuid`,
			block.ask, block.id, block.document)
	}
	testserver.AwaitBackgroundWrites(t, served)
	testserver.SafeHorizon(t, served)
	for _, window := range []struct {
		kind, owner, project string
		cosine               float64
	}{
		{"message_block", refs.ItemMessage.WindowOwnerKey(row.message), project, 0.985},
		{"ask_part", refs.ItemAsk.WindowOwnerKey(row.noBlock), project, 0.975},
		{"ask_part", refs.ItemAsk.WindowOwnerKey(row.blockHere), project, 0.97},
		{"ask_part", refs.ItemAsk.WindowOwnerKey(row.blockElsewhere), project, 0.965},
		{"ask_part", refs.ItemAsk.WindowOwnerKey(row.otherAsk), other, 0.96},
	} {
		cutWriteLabelledWindow(t, database, embedder, window.kind, window.owner, "a window of a post on an issue with no whole-issue event",
			window.cosine, window.project, window.owner)
	}
	var stateEvents int
	if err := database.Pool.QueryRow(ctx, `select count(*) from public.events where issue_key = any($1) and type = any($2)`,
		[]string{row.issue, row.otherIssue}, asof.IssueStateTypes()).Scan(&stateEvents); err != nil {
		t.Fatalf("count the whole-issue events of %s and %s: %v", row.issue, row.otherIssue, err)
	}
	if stateEvents != 0 {
		t.Fatalf("the issues %s and %s hold %d whole-issue events, want none: the fixture's rows must stay ones with no whole-issue event",
			row.issue, row.otherIssue, stateEvents)
	}
	return row
}

func cutWriteLabelledWindow(t *testing.T, database *store.Store, embedder *apitest.FakeEmbedder, kind, owner, snapshot string, cosine float64, project, what string) {
	t.Helper()
	var labelled string
	if err := database.Pool.QueryRow(t.Context(), `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		values ($1, $2, $3, md5($2), md5($2), $4, $5::vector, now(), array['b1'])
		returning coalesce(project_key, '')`,
		kind, owner+"#c1", snapshot, embedder.Identity(), embed.Literal(apitest.AngledVector(cosine, 2))).Scan(&labelled); err != nil {
		t.Fatalf("write the window of %s: %v", what, err)
	}
	if labelled != project {
		t.Fatalf("the window of %s took the project %q from embeddings_project_key_label, want %s, its issue's", what, labelled, project)
	}
}

func cutKeepsEventlessIssuePosts(t *testing.T, arms map[string]cutWalkArm, row cutEventlessIssue, label string) {
	t.Helper()
	for _, post := range []struct {
		kind, owner, what, issue string
		kept                     bool
	}{
		{"message", refs.ItemMessage.WindowOwnerKey(row.message), "the message", row.issue, false},
		{"ask", refs.ItemAsk.WindowOwnerKey(row.noBlock), "the ask with no block", row.issue, false},
		{"ask", refs.ItemAsk.WindowOwnerKey(row.blockHere), "the ask whose block is in a document of the project searched", row.issue, true},
		{"ask", refs.ItemAsk.WindowOwnerKey(row.blockElsewhere), "the ask whose block is in a document of another project", row.issue, false},
		{"ask", refs.ItemAsk.WindowOwnerKey(row.otherAsk), "the ask of another project's issue whose block is in a document of the project searched", row.otherIssue, false},
	} {
		arm := arms[post.kind]
		for at, kept := range cutSidesKeep(arm.head.rows, arm.main.rows, post.owner) {
			if kept != post.kept {
				t.Errorf("%s: the %s arm's walk on %s side keeps a window of %s on the issue %s, which does not exist at the cut: %t, want %t",
					label, post.kind, cutSides[at], post.what, post.issue, kept, post.kept)
			}
		}
	}
}

func cutControlEventlessIssue(t *testing.T, database *store.Store, search cutSearch, arms map[string]cutWalkArm, cut asof.Cut, label string) {
	t.Helper()
	test := searchkit.SearchAsOfEntryIssueAtCutForTest(cut.Literal())
	if count := strings.Count(search.live.SQL, test); count != 2 {
		t.Fatalf("%s: the head's statement holds %d of the post windows' test that the issue exists at the cut, want 2, one in the ask arm and one in the message arm: the control has nothing to plant on",
			label, count)
	}
	planted := search.live
	planted.SQL = strings.ReplaceAll(planted.SQL, test, "true")
	cutControlPostArms(t, database, search, arms, planted, label, func(kind string) string {
		return "made the " + kind + " arm's test that a post's issue exists at the cut true"
	})
}

func cutControlPostFilters(t *testing.T, database *store.Store, search cutSearch, arms map[string]cutWalkArm, cut asof.Cut, label string) {
	t.Helper()
	at := cut.Literal()
	planted := search.live
	for _, of := range []struct{ kind, posts, post string }{{"ask", askrows.Judged(askrows.ID, askrows.EditedAt), "k"}, {"message", "messages", "m"}} {
		filters := searchkit.SearchAsOfPostFiltersForTest(of.posts, of.post, at)
		if count := strings.Count(planted.SQL, filters); count != 1 {
			t.Fatalf("%s: the head's statement holds %d of the %s arm's status and updated_since filters %q, want 1: the control has nothing to plant on",
				label, count, of.kind, filters)
		}
		planted.SQL = strings.Replace(planted.SQL, filters, "", 1)
	}
	cutControlPostArms(t, database, search, arms, planted, label, func(kind string) string {
		return "took the status and updated_since filters out of the " + kind + " arm"
	})
}

func cutControlPostArms(t *testing.T, database *store.Store, search cutSearch, arms map[string]cutWalkArm, planted explaintest.Statement, label string, did func(kind string) string) {
	t.Helper()
	kinds := []string{"ask", "message"}
	heads := cutWalkSides(t, database, planted, kinds)
	for _, kind := range kinds {
		held := arms[kind]
		arm := cutWalkArmOfSides(t, database, search.raw[kind], search.main, kind, heads[kind], held.main, held.unlimited)
		problems := cutArmProblems(label+" representative windows of the "+kind+" arm", arm)
		if len(problems) == 0 {
			t.Errorf("%s: the control %s, and neither the rules nor rule 5 found a problem", label, did(kind))
			continue
		}
		t.Logf("%s: the control %s, and the checker found it: %s", label, did(kind), problems[0].text)
	}
}

func cutArmProblems(stage string, arm cutWalkArm) []cutRuleProblem {
	return slices.Concat(cutWalkRules(arm.kind, arm.limit, arm.head, arm.main),
		cutStageProblems(stage, arm.head.representativeRows(), arm.main.representativeRows()))
}

func cutReadsCutNow(t *testing.T, database *store.Store) asof.Cut {
	t.Helper()
	return cutReadsCutNowWith(t, database, apitest.FillTextVersionsPast)
}

func cutReadsCutNowWith(t *testing.T, database *store.Store, fill func(testing.TB, *store.Store, asof.Cut)) asof.Cut {
	t.Helper()
	ctx := t.Context()
	var now time.Time
	if err := database.Pool.QueryRow(ctx, "select clock_timestamp()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	cut := asof.CutAt(now)
	fill(t, database, cut)
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "vacuum analyze"); err != nil {
		t.Fatal(err)
	}
	return cut
}

func cutReadsCostProblems(t *testing.T, head, main map[string]cutReadsArm, label string) map[string]string {
	t.Helper()
	problems := make(map[string]string)
	for _, kind := range searchKindsAsked(searchkit.SearchMeaningUnindexedKindsForTest) {
		headArm, mainArm := head[searchMeaningArmKinds[kind]], main[searchMeaningArmKinds[kind]]
		if headArm.blocks == 0 || mainArm.blocks == 0 {
			problems[kind] = fmt.Sprintf("rule 6: the %s arm has no measured reads (main's %.0f blocks, the head's %.0f)",
				kind, mainArm.blocks, headArm.blocks)
			continue
		}
		ratio := headArm.blocks / mainArm.blocks
		t.Logf("READ COST %s arm=%s main=%.0f head=%.0f ratio=%.3f main_walk=%.0f head_walk=%.0f checked=%.0f",
			label, kind, mainArm.blocks, headArm.blocks, ratio, mainArm.walk, headArm.walk, headArm.checked)
		if headArm.blocks > mainArm.blocks {
			problems[kind] = fmt.Sprintf("rule 6: the %s arm reads %.0f blocks under the head's statement at the cut, %.3f times the %.0f it reads under main's",
				kind, headArm.blocks, ratio, mainArm.blocks)
			t.Logf("%s: the %s arm under the head's statement at the cut, by scan:\n%s", label, kind, headArm.reads)
			t.Logf("%s: the %s arm under main's statement at the cut, by scan:\n%s", label, kind, mainArm.reads)
		}
	}
	return problems
}

func cutReadsVersionProblem(t *testing.T, head map[string]cutReadsArm, kind, label string) string {
	t.Helper()
	arm := head[searchMeaningArmKinds[kind]]
	t.Logf("VERSION READS %s arm=%s version_reads=%.0f checked=%.0f", label, kind, arm.versionReads, arm.checked)
	if arm.versionReads > 0 && arm.versionReads < arm.checked {
		return ""
	}
	return fmt.Sprintf("the %s arm reads its version %.0f times for %.0f windows it checks under the head's statement at the cut, want at least one version read and fewer than the windows checked",
		kind, arm.versionReads, arm.checked)
}

func cutReadsVersionHolds(t *testing.T, head map[string]cutReadsArm, kind, label string) {
	t.Helper()
	if problem := cutReadsVersionProblem(t, head, kind, label); problem != "" {
		t.Errorf("%s: %s", label, problem)
	}
}

func holdCutPlannerInputs(t *testing.T, database *store.Store) cutReadsSampler {
	t.Helper()
	ctx := t.Context()
	connection, err := database.Pool.Dedicated(ctx, "test-cut-planner-inputs")
	if err != nil {
		t.Fatalf("open the connection that keeps the planner inputs stable: %v", err)
	}
	testcleanup.Add(t, func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := connection.Close(cleanup); err != nil {
			t.Errorf("close the planner input connection: %v", err)
		}
	})
	tx, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that keeps the planner inputs stable: %v", err)
	}
	testcleanup.Add(t, func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := tx.Rollback(cleanup); err != nil {
			t.Errorf("release the planner input locks: %v", err)
		}
	})
	if err := storetest.LetSitIdle(ctx, tx); err != nil {
		t.Fatal(err)
	}
	explainHoldPlannerInputs(t, tx, "historical search case")
	return cutReadsSampler{database: database, inputsHeld: true}
}

func cutReadsHold(t *testing.T, sampler cutReadsSampler, live, main explaintest.Statement, label string) (headReads, mainReads map[string]cutReadsArm) {
	t.Helper()
	done := searchWindowPhase(t, "frozen-buffers")
	mainReads = sampler.armBlocks(t, main)
	done()
	done = searchWindowPhase(t, "head-buffers")
	headReads = sampler.armBlocks(t, live)
	done()
	problems := cutReadsCostProblems(t, headReads, mainReads, label)
	for _, kind := range searchKindsAsked(searchkit.SearchMeaningUnindexedKindsForTest) {
		if problem, found := problems[kind]; found {
			t.Errorf("%s: %s", label, problem)
		}
	}
	return headReads, mainReads
}

func cutControlReadsMainAsHead(t *testing.T, sampler cutReadsSampler, main explaintest.Statement, mainReads map[string]cutReadsArm, label string) {
	t.Helper()
	defer searchWindowPhase(t, "self-buffer-control")()
	label += " control of rule 6 with main's statement as the head's"
	again := sampler.armBlocks(t, main)
	problems := cutReadsCostProblems(t, again, mainReads, label)
	unequal := cutReadsUnequalArms(again, mainReads)
	for _, kind := range searchKindsAsked(searchkit.SearchMeaningUnindexedKindsForTest) {
		if problem, found := problems[kind]; found {
			t.Errorf("%s: the checker found a problem where both sides run main's statement: %s", label, problem)
		}
		if problem, found := unequal[kind]; found {
			t.Errorf("%s: %s", label, problem)
		}
	}
	cutControlReadsPlantedRead(t, sampler, main, mainReads, label)
}

func cutReadsUnequalArms(reads, mainReads map[string]cutReadsArm) map[string]string {
	problems := make(map[string]string)
	for _, kind := range searchKindsAsked(searchkit.SearchMeaningUnindexedKindsForTest) {
		arm, mainArm := reads[searchMeaningArmKinds[kind]], mainReads[searchMeaningArmKinds[kind]]
		if arm.blocks != mainArm.blocks {
			problems[kind] = fmt.Sprintf("the %s arm reads %.0f blocks as the head's side and %.0f as main's, a ratio of %.3f, want exactly 1; the counted runs read %v blocks of the catalogs as the head's side and %v as main's",
				kind, arm.blocks, mainArm.blocks, arm.blocks/mainArm.blocks, arm.catalogReads, mainArm.catalogReads)
		}
	}
	return problems
}

const cutReadsPlantedRead = "(select count(*) from public.projects planted) >= 0"

func cutControlReadsPlantedRead(t *testing.T, sampler cutReadsSampler, main explaintest.Statement, mainReads map[string]cutReadsArm, label string) {
	t.Helper()
	defer searchWindowPhase(t, "planted-read-control")()
	label += ", with a read of projects planted in each arm's walk"
	planted := main
	for _, kind := range searchKindsAsked(searchkit.SearchMeaningUnindexedKindsForTest) {
		walk := cutWalkTest(kind)
		if count := strings.Count(planted.SQL, walk); count != 1 {
			t.Fatalf("%s: main's statement holds %d of the %s arm's walk test %q, want 1: the control has nothing to plant on", label, count, kind, walk)
		}
		planted.SQL = strings.Replace(planted.SQL, walk, walk+" and "+cutReadsPlantedRead, 1)
	}
	reads := sampler.armBlocks(t, planted)
	unequal := cutReadsUnequalArms(reads, mainReads)
	for _, kind := range searchKindsAsked(searchkit.SearchMeaningUnindexedKindsForTest) {
		copied, mainArm := reads[searchMeaningArmKinds[kind]], mainReads[searchMeaningArmKinds[kind]]
		if problem, found := unequal[kind]; found && copied.blocks > mainArm.blocks {
			t.Logf("%s: the control planted a read of projects in the %s arm's walk, and the comparison found it, %.0f blocks more: %s", label, kind, copied.blocks-mainArm.blocks, problem)
			continue
		}
		t.Errorf("%s: the control planted a read of projects in the %s arm's walk, and the comparison did not find the arm reading more: the copy's arm reads %.0f blocks and main's %.0f",
			label, kind, copied.blocks, mainArm.blocks)
	}
}

const cutReadsPlantedScan = "select count(*) from public.embeddings planted where vector_dims(planted.embedding) > 0"

func cutControlReadsExtraScan(t *testing.T, sampler cutReadsSampler, head explaintest.Statement, mainReads map[string]cutReadsArm, label string, crossing bool) {
	t.Helper()
	defer searchWindowPhase(t, "extra-scan-control")()
	label += " control of rule 6 with extra scans of embeddings in the head's walks"
	scans := func(kind string) int {
		if crossing && kind == "message" {
			return 3
		}
		return 1
	}
	planted := head
	for _, kind := range searchKindsAsked(searchkit.SearchMeaningUnindexedKindsForTest) {
		window := "'" + searchMeaningArmKinds[kind] + "'"
		walk := apitest.SearchTextsNearest + "(" + window
		if count := strings.Count(planted.SQL, walk); count != 1 {
			t.Fatalf("%s: the head's statement holds %d of the %s arm's comparison %q, want 1: the control has nothing to plant on", label, count, kind, walk)
		}
		probe := "(" + cutReadsPlantedScan + ") >= 0"
		if n := scans(kind); n > 1 {
			probe = "(select sum(extra.count) from (" + strings.Repeat(cutReadsPlantedScan+" union all ", n-1) + cutReadsPlantedScan + ") extra) >= 0"
		}
		planted.SQL = strings.Replace(planted.SQL, walk, apitest.SearchTextsNearest+"(case when "+probe+" then "+window+" end", 1)
	}
	reads := sampler.armBlocks(t, planted)
	problems := cutReadsCostProblems(t, reads, mainReads, label)
	for _, kind := range searchKindsAsked(searchkit.SearchMeaningUnindexedKindsForTest) {
		cutControlReadsFound(t, label, kind, fmt.Sprintf("planted extra embedding reads in the head's %s arm (scans: %d)", kind, scans(kind)), reads, mainReads, problems)
	}
}

func cutControlReadsDoubledCheck(t *testing.T, sampler cutReadsSampler, head explaintest.Statement, headReads map[string]cutReadsArm, label string) {
	t.Helper()
	defer searchWindowPhase(t, "doubled-check-control")()
	label += " control of the read count with the issue arm's check made twice for each window"
	visibility := searchkit.SearchAsOfVisibleItemForTest("issue", "e.id", searchkit.SearchMeaningSeenParamForTest)
	_, after, _ := strings.Cut(head.SQL, cutReadsCheckAnchor(visibility))
	check, _, found := strings.Cut(after, " end as kept")
	planted := head
	planted.SQL = cutReadsPlantBeforeCheck(t, head.SQL, visibility, check+" twice", label)
	if !found || !strings.HasPrefix(check, "(select ") || !strings.HasSuffix(check, ")") {
		t.Fatalf("%s: the issue arm's walk holds no check, a scalar subquery, between its test of a window's visibility and the end of kept: the control has nothing to plant on", label)
	}
	arm := searchMeaningArmKinds["issue"]
	copied, own := sampler.armBlocks(t, planted)[arm], headReads[arm]
	t.Logf("READ COST %s arm=issue head=%.0f copy=%.0f rows=%.0f head_walk=%.0f copy_walk=%.0f",
		label, own.blocks, copied.blocks, own.rows, own.walk, copied.walk)
	if own.rows <= 0 || copied.walk != own.walk || copied.blocks-own.blocks < own.rows {
		t.Errorf("%s: the copy's issue arm walks %.0f and reads %.0f blocks, want the head's walk of %.0f and at least one block more than the head's %.0f for each of its %.0f rows: the count does not see the check made twice",
			label, copied.walk, copied.blocks, own.walk, own.blocks, own.rows)
	}
}

func cutControlReadsVersion(t *testing.T, sampler cutReadsSampler, head explaintest.Statement, cut asof.Cut, label string) {
	t.Helper()
	defer searchWindowPhase(t, "early-version-control")()
	label += " control with the issue's version read before the row filters"
	visibility := searchkit.SearchAsOfVisibleItemForTest("issue", "e.id", searchkit.SearchMeaningSeenParamForTest)
	probe := searchkit.SearchAsOfVersionAtForTest("issue", "e.id", "n.body", cut.Literal())
	planted := head
	planted.SQL = cutReadsPlantBeforeCheck(t, head.SQL, visibility, probe, label)
	reads := sampler.armBlocks(t, planted)
	problem := cutReadsVersionProblem(t, reads, "issue", label)
	arm := reads[searchMeaningArmKinds["issue"]]
	if problem != "" && arm.checked > 0 && arm.versionReads >= arm.checked {
		t.Logf("%s: the control read the issue's version before the row filters, and the checker found it: %s", label, problem)
		return
	}
	t.Errorf("%s: the control read the issue's version before the row filters, and the checker did not find versionReads >= checked: the copy reads %.0f versions for %.0f windows checked; problem %q",
		label, arm.versionReads, arm.checked, problem)
}

func cutReadsCheckAnchor(visibility string) string {
	return "case when " + visibility + " then "
}

func cutReadsPlantBeforeCheck(t *testing.T, sql, visibility, probe, label string) string {
	t.Helper()
	anchor := cutReadsCheckAnchor(visibility)
	if count := strings.Count(sql, anchor); count != 1 {
		t.Fatalf("%s: the statement holds %d of the arm's test of a window's visibility before its check, want 1: the control has nothing to plant on", label, count)
	}
	return strings.Replace(sql, anchor, strings.TrimSuffix(anchor, " then ")+" and (select count(*) from "+probe+") >= 0 then ", 1)
}

func cutControlReadsFound(t *testing.T, label, kind, fault string, reads, mainReads map[string]cutReadsArm, problems map[string]string) {
	t.Helper()
	copied, mainArm := reads[searchMeaningArmKinds[kind]], mainReads[searchMeaningArmKinds[kind]]
	if problem, found := problems[kind]; found && copied.blocks > 0 && mainArm.blocks > 0 {
		t.Logf("%s: the control %s, and the checker found it: %s", label, fault, problem)
		return
	}
	t.Errorf("%s: the control %s, and the checker did not find the arm reading more than main's: the copy's arm reads %.0f blocks, main's %.0f",
		label, fault, copied.blocks, mainArm.blocks)
}
