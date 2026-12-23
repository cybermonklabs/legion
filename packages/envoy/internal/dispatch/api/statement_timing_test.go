package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	issueListTimingLimit      = 20
	issueListTimingOffset     = 0
	relatedTermsRefreshRounds = 11
	relatedTermsRefreshWrites = 20
)

// TestStatementTimings measures this package's changed statements on the seeded measurement
// database (benchtime), which DISPATCH_BENCH_DATABASE_URL names. CI never sets that variable, so
// CI never runs a measurement; search_bench_test.go and related_recall_test.go are gated the
// same way.
//
// Which protocol each statement is under, and why:
//
//   - Protocol 1 pairs, whose two sides one schema runs: the issue list unpaged and paged, the
//     project list, agentLastActivity, the issue's children, the five statements of search's
//     document arm - searchQuery, searchQueryMeaning, relatedKeywordQuery, relatedMeaningQuery
//     and relatedProbeSQL - the newest event under each priority, which the priorities read's
//     walking statement (priorityReadWalkQuery) reads among its parts, with a report of the
//     newest event alone with its walk keyed (priorityNewestEventKeyedWalkQuery) and one of
//     main's text with its walk keyed (keyedWalkOverMainsNewestEventQuery), and the move into
//     backlog or icebox (backlogMoveLateral) in the second fault of the read's statement and in
//     the listing with ?moved=true, each without and with
//     events_backlog_moves, with a reading of each walk over the members alone: main's
//     (memberWalkQuery) and the walk keyed through issues_parent_key (keyedMemberWalkQuery). The
//     listing and the project list add no migration, agentLastActivity reads
//     events_session_actor_created_at_idx, which migration 0026 built, the children read walks
//     issues_parent_key, the document arm's older text reads artifact_versions, a table this
//     release's schema still holds, and the newest event and its keyed walks read issues_pkey,
//     issues_parent_key and events_issue_key_seq_key, which no
//     migration of this release adds; so on a database at this release's schema both texts of
//     each are measurable, and the pair is the committed regression check. The move's two
//     sides are one text, and the before side drops events_backlog_moves, which migration
//     20261125131100 of this release adds, in its measuring transaction, which is rolled back; so
//     the same database holds both of its sides too. The two related statements are gated on the
//     document arm they share and reported whole beside it, for the reason given where that pair
//     is measured. The newest event and the backlog move are gated on their top plan node's shared
//     buffers too, for the reason given where each is measured.
//
//   - Protocol 2, one side alone: listIssueAsksQueryAll, listIssueRootMessagesQuery and
//     listArtifactAsksQueryOpen. This release edits the two ask statements only to read each
//     ask's answer state off its node (asks.NodeAnswerColumn), and listArtifactAsksQueryOpen also to
//     pick its open asks by that state (asks.NodeStateOf); their gain is
//     asks_issue_key (20261101182426) and messages_issue_roots (20261101182433), and for the
//     artifact list the drop of asks_open_artifact (20261101182440), whose before side needs
//     that index present. No one schema holds both sides of those, so each is measured alone,
//     with its plan: on a database at this release's schema that reading is the after side, and
//     on one migrated from the release before it the same three readings are the before side,
//     which is what the after side is compared with. That older database also has no
//     document_search (20261101182447), so this release's text of the five document-arm
//     statements cannot run on it: there each of the five is measured as its before text alone,
//     under the name it carries here - a pair's name for the three gated whole, and a Report's
//     name for the two related statements that are gated on the arm they share.
//
// Every before text is the text the release before this change runs, which this package already
// holds as an oracle - issue_list_equality_test.go, agent_activity_test.go,
// issue_children_test.go, document_search_oracle_test.go and search_oracle_test.go - read from
// there rather than copied a second time: two copies of one statement drift apart, and those
// oracles are what the package's equality tests are held to. The newest event's before text is
// main's, which priority_newest_event_test.go holds as its oracle in the same way.
//
//nolint:paralleltest // its assertion compares two timings. Each pair fails unless the after text's median is below the before text's (benchtime.Pair, PairSeries) or within a bound of it (PairWithin), and a reading taken beside another test's work is that test's reading too.
func TestStatementTimings(t *testing.T) {
	runner := benchtime.Open(t, os.Getenv(benchtime.DatabaseURLEnv))
	subjects := runner.Subjects()

	filters := []any{subjects.Project, "", "", nil, []string{}, false, []int16{}, false}
	listArguments := slices.Concat(filters, []any{nil, nil, []string{}, false, false, false, false, "", ""})
	listArguments[1] = []string{}
	runner.Pair(t, "the issue list, unpaged",
		benchtime.Statement{SQL: mainListIssuesQuery, Args: filters},
		benchtime.Statement{SQL: listingTextsV1.walk.unpaged, Args: listArguments})
	runner.Pair(t, "the issue list, the first page of 20",
		benchtime.Statement{SQL: mainListIssuesQuery, Args: filters},
		benchtime.Statement{SQL: listingTextsV1.walk.paged,
			Args: slices.Concat(listArguments, []any{issueListTimingLimit, issueListTimingOffset})})

	runner.Pair(t, "the project list",
		benchtime.Statement{SQL: mainProjectList},
		benchtime.Statement{SQL: projectListQuery})

	runner.Pair(t, "agentLastActivity",
		benchtime.Statement{SQL: mainAgentLastActivityQuery, Args: []any{subjects.Sessions}},
		benchtime.Statement{SQL: agentLastActivityQuery, Args: []any{subjects.Sessions}})

	runner.Pair(t, "the issue's children",
		benchtime.Statement{SQL: mainIssueChildrenQuery, Args: []any{subjects.Issue}},
		benchtime.Statement{SQL: issueChildrenStatement, Args: []any{subjects.Issue}})

	thisReleasesSchema := databaseHoldsDocumentSearch(t, runner)
	oneSide := runner.After
	if !thisReleasesSchema {
		oneSide = runner.Before
	}
	oneSide(t, "listIssueAsksQueryAll",
		benchtime.Statement{SQL: listIssueAsksQueryAll, Args: []any{subjects.Issue}})
	oneSide(t, "listIssueRootMessagesQuery",
		benchtime.Statement{SQL: listIssueRootMessagesQuery, Args: []any{subjects.Issue}})
	oneSide(t, "listArtifactAsksQueryOpen",
		benchtime.Statement{SQL: listArtifactAsksQueryOpen, Args: []any{subjects.AnchoredDocument}})

	word := subjects.MediumWord
	searchArguments := []any{word, subjects.Project, searchDefaultLimit, firstTerm(word), headlineOptions,
		0, contracts.SearchKindDepth, searchFusionK}
	meaning := []any{subjects.QueryVector, searchMeaningFloor, subjects.EmbeddingModel}
	lexemes := []string{subjects.RareWord, subjects.MediumWord, subjects.CommonWord}
	weights := []float64{2.5, 1.5, 0.5}
	quoted := make([]string, 0, len(lexemes))
	for _, lexeme := range lexemes {
		quoted = append(quoted, "'"+lexeme+"'")
	}
	lexemeQuery := strings.Join(quoted, " | ")
	relatedArguments := []any{lexemeQuery, subjects.Project, suggestionSearchDepth,
		subjects.RareWord, headlineOptions, 0, contracts.SearchKindDepth, searchFusionK}

	meaningSetup := searchMeaningScan
	searchMeaningArguments := slices.Concat(searchArguments, meaning)
	afterParameters := searchParameters{text: word, project: subjects.Project, limit: searchDefaultLimit, viewer: everyProjectViewer}
	afterSearchArguments := searchQueryArguments(t.Context(), afterParameters)
	afterSearchMeaningArguments := slices.Concat(afterSearchArguments[:8], meaning, afterSearchArguments[8:])
	relatedKeywordArguments := slices.Concat(relatedArguments, []any{lexemes, weights})
	relatedMeaningArguments := slices.Concat(relatedArguments, meaning, []any{lexemes, weights})
	excludedOwners := []any{[]string{"issue:" + subjects.Issue}}
	relatedKeywordExcludingArguments := slices.Concat(relatedKeywordArguments, excludedOwners, documentSearchSeen())
	relatedMeaningExcludingArguments := slices.Concat(relatedMeaningArguments, excludedOwners, documentSearchSeen())
	probeArguments := []any{subjects.Project, subjects.ProbeLexemes, subjects.Issue, (*string)(nil)}

	if !thisReleasesSchema {
		runner.Before(t, "searchQuery, keywords only",
			benchtime.Statement{SQL: mainSearchQuery, Args: searchArguments})
		runner.Before(t, "searchQueryMeaning",
			benchtime.Statement{SQL: mainSearchQueryMeaning, Args: searchMeaningArguments})
		runner.Before(t, "relatedKeywordQuery, the whole statement",
			benchtime.Statement{SQL: mainRelatedKeywordQuery, Args: relatedKeywordArguments})
		runner.Before(t, "relatedMeaningQuery, the whole statement", benchtime.Statement{
			SQL:   mainRelatedMeaningQuery,
			Args:  relatedMeaningArguments,
			Setup: meaningSetup,
		})
		runner.Before(t, "relatedProbeSQL",
			benchtime.Statement{SQL: mainRelatedProbeSQL, Args: probeArguments})
		return
	}

	database := benchtime.OpenStore(t, os.Getenv(benchtime.DatabaseURLEnv))
	present := searchKinds(0).statements()
	engine, err := readSearchEngine(context.Background(), database.Pool, afterParameters.text)
	if err != nil {
		t.Fatalf("read %q: %v", afterParameters.text, err)
	}
	if !afterParameters.namesProjects() {
		t.Fatalf("the pairs measure a scoped search of the present, but afterParameters names no project")
	}
	countWorkMem := afterParameters.countScan()
	afterRead, afterPath := bm25ReadOf(t, database, afterParameters)
	read := benchtime.Statement{SQL: afterRead, Args: searchBM25ReadArguments(afterParameters, engine, present.bm25ReadNames[afterPath]),
		Setup: afterParameters.readScan(nil)}
	count := benchtime.Statement{SQL: present.bm25Count, Args: searchBM25CountArguments(afterParameters, engine),
		Setup: append([]string{searchBM25ReadPlanReset}, countWorkMem...)}
	countReset := []string{searchCountWorkMemReset}
	runner.PairSeries(t, "searchQuery, keywords only",
		benchtime.Statement{SQL: mainSearchQuery, Args: searchArguments, Setup: countWorkMem},
		[]benchtime.Statement{read, count, {SQL: present.keyword, Setup: countReset,
			Args: bm25ReadAnswered(t, context.Background(), database, afterParameters, afterSearchArguments)}})
	meaningRead := read
	meaningRead.Setup = afterParameters.readScan(meaningSetup)
	runner.PairSeries(t, "searchQueryMeaning, main's at 497581c7",
		benchtime.Statement{SQL: mainAt4975SearchQueryMeaningScoped, Args: mainAt4975Arguments(afterSearchMeaningArguments, true),
			Setup: slices.Concat(meaningSetup, countWorkMem)},
		[]benchtime.Statement{meaningRead, count, {SQL: present.meaningScoped, Setup: countReset,
			Args: bm25ReadAnswered(t, context.Background(), database, afterParameters, afterSearchMeaningArguments)}})
	documentLegArguments := []any{lexemeQuery, subjects.Project, lexemes, weights, access.VisibilityArgument(everyProjectViewer)}
	runner.Pair(t, "the document arm relatedKeywordQuery and relatedMeaningQuery share",
		benchtime.Statement{
			SQL:  documentLegStatement(mainRelatedDocumentKeywordLeg, mainRelatedTermWeights),
			Args: documentLegArguments,
		},
		benchtime.Statement{
			SQL:  documentLegStatement(relatedDocumentKeywordLeg, relatedTermWeights),
			Args: documentLegArguments,
		})
	runner.Report(t, "relatedKeywordQuery, the whole statement",
		benchtime.Statement{SQL: mainRelatedKeywordQuery, Args: relatedKeywordArguments},
		benchtime.Statement{SQL: relatedKeywordExcludingQuery, Args: relatedKeywordExcludingArguments})
	runner.Report(t, "relatedMeaningQuery, the whole statement, main's at 497581c7",
		benchtime.Statement{SQL: mainAt4975RelatedMeaningScopedQuery, Args: withoutViewer(searchArgumentsWithoutOrigins(slices.Concat(relatedMeaningArguments, documentSearchSeen()))),
			Setup: meaningSetup},
		benchtime.Statement{SQL: relatedMeaningScopedExcludingQuery, Args: relatedMeaningExcludingArguments, Setup: meaningSetup})

	runner.Pair(t, "relatedProbeSQL",
		benchtime.Statement{SQL: mainRelatedProbeSQL, Args: probeArguments},
		benchtime.Statement{SQL: relatedProbeSQL, Args: probeArguments})

	ids, keys, priorities := priorityReadSeed(t, database)
	measurePriorityNewestEvent(t, runner, database, ids, keys, priorities)
	measureBacklogMoveAndMemberWalk(t, runner, ids, keys, priorities)
}

const (
	priorityNewestEventTiming = "the priorities read's whole statement against main's newest event"
	priorityKeyedWalkTiming   = priorityNewestEventTiming + ", newest event alone with the walk keyed"
	mainKeyedWalkTiming       = priorityNewestEventTiming + ", main's text with the walk keyed"
)

const keyedMemberTerms = `members_seed as (
		select ($1::text[])[i] as key, ($2::text[])[i] as priority
		from generate_subscripts($1::text[], 1) as seed(i)
	), members_spread as (
		select s.key, s.priority, 0 as depth from members_seed s
		union all
		select c.key, m.priority, m.depth + 1
		from members_spread m
		cross join lateral (
			select c.key from issues c where c.parent_key = m.key offset 0
		) c
		where m.depth < 32
	), members as (
		select distinct key, priority from members_spread
	)`

const priorityNewestEventKeyedWalkQuery = `with recursive ` + keyedMemberTerms + `, member_event as materialized (
		select member_issue.key, last_seq_event.created_at
		from (select distinct key from members) member_issue
		cross join lateral (
			select i.key, i.last_seq, i.project_key from issues i where i.key = member_issue.key offset 0
		) i
		cross join lateral (
			select last_seq_event.created_at
			from events last_seq_event
			where last_seq_event.issue_key = i.key and last_seq_event.seq = i.last_seq
			limit 1
		) last_seq_event
		where (cardinality($3::text[]) = 0 or i.project_key = any($3::text[]))
	)
	select m.priority, max(member_event.created_at)
	from members m
	join member_event on member_event.key = m.key
	group by m.priority`

const keyedWalkOverMainsNewestEventQuery = `with recursive ` + keyedMemberTerms + `
	select m.priority, max(e.created_at)
	from members m
	cross join lateral (
		select i.key, i.project_key from issues i where i.key = m.key offset 0
	) i
	join events e on e.issue_key = i.key
	where (cardinality($3::text[]) = 0 or i.project_key = any($3::text[]))
	group by m.priority`

func measurePriorityNewestEvent(t *testing.T, runner *benchtime.Runner, database *store.Store, ids, keys, priorities []string) {
	t.Helper()
	arguments := []any{keys, priorities, []string{}}
	texts := []struct{ name, sql, memberIssueSubplan string }{
		{"main's text (mainPriorityNewestEventQuery)", mainPriorityNewestEventQuery, ""},
		{"the priorities read's walking statement (priorityReadWalkQuery)", priorityReadWalkQuery, priorityMemberIssueCTE},
		{"the keyed-walk text (priorityNewestEventKeyedWalkQuery)", priorityNewestEventKeyedWalkQuery, ""},
		{"main's text with the walk keyed (keyedWalkOverMainsNewestEventQuery)", keyedWalkOverMainsNewestEventQuery, ""},
	}
	for _, text := range texts {
		t.Logf("%s: %s, sha256 %x:\n%s", priorityNewestEventTiming, text.name, sha256.Sum256([]byte(text.sql)), text.sql)
	}
	mains := benchtime.Statement{SQL: mainPriorityNewestEventQuery, Args: arguments}
	reads := benchtime.Statement{SQL: priorityReadWalkQuery, Args: []any{ids, []string{}}}
	keyed := benchtime.Statement{SQL: priorityNewestEventKeyedWalkQuery, Args: arguments}
	mainsKeyed := benchtime.Statement{SQL: keyedWalkOverMainsNewestEventQuery, Args: arguments}

	runner.Pair(t, priorityNewestEventTiming, mains, reads)
	runner.Report(t, priorityKeyedWalkTiming, mains, keyed)
	runner.Report(t, mainKeyedWalkTiming, mains, mainsKeyed)
	for _, keyedWalk := range []struct {
		name, text, wantName string
		want                 func(t *testing.T) map[string]time.Time
	}{
		{priorityKeyedWalkTiming, priorityNewestEventKeyedWalkQuery, "the priorities read's walking statement", func(t *testing.T) map[string]time.Time {
			return priorityReadNewestEvents(t, database, priorityReadWalkQuery, ids, []string{})
		}},
		{mainKeyedWalkTiming, keyedWalkOverMainsNewestEventQuery, "main's text", func(t *testing.T) map[string]time.Time {
			return newestEventTimes(t, database, mainPriorityNewestEventQuery, keys, priorities, []string{})
		}},
	} {
		t.Run(keyedWalk.name+", its rows", func(t *testing.T) {
			want := keyedWalk.want(t)
			got := newestEventTimes(t, database, keyedWalk.text, keys, priorities, []string{})
			t.Logf("%s answers %d priorities, and the text with the walk keyed %d", keyedWalk.wantName, len(want), len(got))
			if len(want) == 0 {
				t.Errorf("%s answers no priority over the %d relations, so the comparison holds nothing", keyedWalk.wantName, len(keys))
			}
			if !maps.EqualFunc(got, want, time.Time.Equal) {
				t.Errorf("the text with the walk keyed answers\n%v\nwant %s's\n%v", got, keyedWalk.wantName, want)
			}
		})
	}
	t.Run(priorityNewestEventTiming+", its top node's buffers", func(t *testing.T) {
		mainBuffers, readBuffers := runner.PairBuffers(t, priorityNewestEventTiming, mains, reads)
		keyedBuffers := runner.ReportBuffers(t, priorityKeyedWalkTiming, mainBuffers, keyed)
		mainsKeyedBuffers := runner.ReportBuffers(t, mainKeyedWalkTiming, mainBuffers, mainsKeyed)
		for index, buffers := range []benchtime.Buffers{mainBuffers, readBuffers, keyedBuffers, mainsKeyedBuffers} {
			for _, plan := range buffers.Plans() {
				logNewestEventWalk(t, texts[index].name, texts[index].memberIssueSubplan, plan)
			}
		}
	})
	t.Run(priorityNewestEventTiming+", its cached plans", func(t *testing.T) {
		runner.ReportCachedPlans(t, priorityNewestEventTiming, mains, reads)
	})
}

func priorityReadSeed(t *testing.T, database *store.Store) (ids, keys, priorities []string) {
	t.Helper()
	ids = livePriorityIDs(t, database)
	keys, priorities = priorityCorpusSeed(t, database, ids)
	if len(keys) == 0 {
		t.Fatalf("the database holds %d live priorities and no advances relation of one, so every statement over the priorities read's relations reads nothing; is it the database cmd/dispatch-seed filled?",
			len(ids))
	}
	t.Logf("the priorities read's seed: %d live priorities and %d advances relations, with no project named", len(ids), len(keys))
	return ids, keys, priorities
}

func livePriorityIDs(t *testing.T, database *store.Store) []string {
	t.Helper()
	nodes, err := prioritystore.List(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read the live priorities: %v", err)
	}
	ids := make([]string, 0, len(nodes))
	for _, node := range nodes {
		ids = append(ids, node.ID)
	}
	return ids
}

const (
	backlogMoveTiming     = "the backlog move and the walk over the members"
	backlogFaultTiming    = "the second fault, without and with events_backlog_moves"
	backlogListingTiming  = "the listing with ?moved=true, without and with events_backlog_moves"
	memberWalkTiming      = "the walk over the members alone"
	keyedMemberWalkTiming = memberWalkTiming + ", keyed through issues_parent_key"
)

var memberWalkQuery = `with recursive ` + priorityMemberTerms + `
	select count(*) from members`

const keyedMemberWalkQuery = `with recursive ` + keyedMemberTerms + `
	select count(*) from members`

func measureBacklogMoveAndMemberWalk(t *testing.T, runner *benchtime.Runner, ids, keys, priorities []string) {
	t.Helper()
	t.Run(backlogMoveTiming, func(t *testing.T) {
		project := runner.Subjects().Project
		t.Logf("%s: the listing of project %s, with no other filter, and moved true", backlogListingTiming, project)
		for _, text := range []struct{ name, sql string }{
			{backlogFaultTiming + ": priorityReadWalkQuery", priorityReadWalkQuery},
			{backlogListingTiming + ": listingTextsV1.walk.unpaged", listingTextsV1.walk.unpaged},
			{memberWalkTiming + ": memberWalkQuery", memberWalkQuery},
			{keyedMemberWalkTiming + ": keyedMemberWalkQuery", keyedMemberWalkQuery},
		} {
			t.Logf("%s, sha256 %x:\n%s", text.name, sha256.Sum256([]byte(text.sql)), text.sql)
		}
		withoutIndex := []string{dropBacklogMoveIndex}
		pairBuffers := func(name string, before, after benchtime.Statement) {
			t.Run(name+", its top node's buffers", func(t *testing.T) {
				runner.PairBuffers(t, name, before, after)
			})
		}
		fault := []any{ids, []string{}}
		faultBefore := benchtime.Statement{SQL: priorityReadWalkQuery, Args: fault, Setup: withoutIndex}
		faultAfter := benchtime.Statement{SQL: priorityReadWalkQuery, Args: fault}
		runner.PairWithin(t, backlogFaultTiming, []benchtime.Statement{faultBefore}, []benchtime.Statement{faultAfter})
		pairBuffers(backlogFaultTiming, faultBefore, faultAfter)
		listing := projectListingArguments(project, true)
		listingBefore := benchtime.Statement{SQL: listingTextsV1.walk.unpaged, Args: listing, Setup: withoutIndex}
		listingAfter := benchtime.Statement{SQL: listingTextsV1.walk.unpaged, Args: listing}
		runner.PairWithin(t, backlogListingTiming, []benchtime.Statement{listingBefore}, []benchtime.Statement{listingAfter})
		pairBuffers(backlogListingTiming, listingBefore, listingAfter)
		for _, walk := range []struct {
			name, sql string
			arguments []any
		}{
			{memberWalkTiming, memberWalkQuery, []any{ids}},
			{keyedMemberWalkTiming, keyedMemberWalkQuery, []any{keys, priorities}},
		} {
			statement := benchtime.Statement{SQL: walk.sql, Args: walk.arguments}
			runner.After(t, walk.name, statement)
			t.Run(walk.name+", its top node's buffers", func(t *testing.T) {
				runner.AfterBuffers(t, walk.name, statement)
			})
		}
	})
}

const newestEventWalkCTE = "CTE members_spread"

func logNewestEventWalk(t *testing.T, text, memberIssueSubplan string, plan benchtime.PlanBuffers) {
	t.Helper()
	var top analyzedNode
	if err := json.Unmarshal(plan.Plan, &top); err != nil {
		t.Fatalf("read the plan of %s under %s: %v", text, plan.Mode, err)
	}
	var walks, memberIssues int
	var walk, members int64
	var visit func(node analyzedNode, inWalk, inMemberIssue bool)
	visit = func(node analyzedNode, inWalk, inMemberIssue bool) {
		switch {
		case node.SubplanName == newestEventWalkCTE:
			walks++
			walk += int64(node.SharedHitBlocks + node.SharedReadBlocks)
			inWalk = true
		case memberIssueSubplan != "" && node.SubplanName == memberIssueSubplan:
			memberIssues++
			inMemberIssue = true
		}
		if !inWalk && node.RelationName == "issues" && (memberIssueSubplan == "" || inMemberIssue) {
			members += int64(node.SharedHitBlocks + node.SharedReadBlocks)
		}
		for _, child := range node.Plans {
			visit(child, inWalk, inMemberIssue)
		}
	}
	visit(top, false, false)
	if walks != 1 {
		t.Errorf("%s under %s holds %d plans of %s, want one:\n%s", text, plan.Mode, walks, newestEventWalkCTE, plan.Explained)
		return
	}
	if memberIssueSubplan != "" && memberIssues != 1 {
		t.Errorf("%s under %s holds %d plans of %s, want one:\n%s", text, plan.Mode, memberIssues, memberIssueSubplan, plan.Explained)
		return
	}
	share := func(buffers int64) string {
		if plan.Shared() == 0 {
			return "no share of none"
		}
		return strconv.FormatFloat(100*float64(buffers)/float64(plan.Shared()), 'f', 1, 64) + "%"
	}
	t.Logf("%s: %s under %s reads %d shared buffers at its top node; the walk over the members (%s) reads %d of them (%s), each member's own issues row %d (%s), and the two together %d (%s)",
		priorityNewestEventTiming, text, plan.Mode, plan.Shared(), newestEventWalkCTE, walk, share(walk),
		members, share(members), walk+members, share(walk+members))
}

func documentLegStatement(documentLeg string, termWeights func(lexemes int) string) string {
	return `
with q as materialized (select $1::tsquery as tsq, ''::text as term, '{}'::text[] as own_keys,
                               ''::text as status_filter, ''::text as author_filter, null::timestamptz as updated_since,
                               $5::jsonb as viewer),
` + termWeights(3) + `document_arm as (
` + documentLeg + `
)
select count(*) from document_arm`
}

var relatedDocumentKeywordLeg = searchDocumentKeywordLeg(relatedCoordinationRank)

func databaseHoldsDocumentSearch(t *testing.T, runner *benchtime.Runner) bool {
	t.Helper()
	var present bool
	if err := runner.Conn().QueryRow(context.Background(), `
		select exists (
			select 1 from information_schema.tables
			where table_schema = current_schema() and table_name = 'document_search'
		)
	`).Scan(&present); err != nil {
		t.Fatalf("read whether this database holds document_search: %v", err)
	}
	return present
}

// TestRelatedTermsRefreshTiming is protocol 3, the refresh's own, and it is a Go test rather
// than a measurement script because the pass it times is Go: refreshSearchTermStats is
// unexported in this package, and nothing outside it can run one pass of this build.
//
// The refresh has no statement pair. The released refresh is a per-project ts_stat rebuild and
// this build's is a drain whose time follows the queue depth, so an empty queue would make it
// trivially faster. The protocol is therefore the wall time of one whole pass before (the
// released full rebuild of every project, runMainSearchTermStatsRebuild), the wall time of one
// whole pass after with no change, and eleven rounds each preceded by a hundred item writes
// outside the timed part - twenty each of title edits, document versions, comments, asks and
// messages - with the median of the eleven reported. Each timed pass after must be below the
// pass before.
//
// It writes 1,100 items to the database it measures and leaves them there, which is what the
// protocol asks for: run it after the statement timings, and re-seed before measuring a row
// count or a checksum. The settling pass between the released rebuild and the first timed pass
// is untimed on purpose: that rebuild moves refreshed_at and writes no snapshot, so the pass
// after it counts every project in full by this build's own rule, and timing that would measure
// a first-use full build rather than the steady state.
//
// Its verdict is the passes' wall time, and no count of the work that the test can read stands
// for it: each side sends the same few statements per project, and the items a pass reports it
// applied are what its statement answers, not the rows Postgres read to apply them, so a step
// that read every item of the project would still report the queue's depth. A reading of the
// clock is the machine's load as much as the pass's work, so the protocol runs only where
// DISPATCH_BENCH_TIMING is set as well as DISPATCH_BENCH_DATABASE_URL: a person runs it on a quiet
// machine, and CI never does.
//
//nolint:paralleltest // its assertion compares two timings, the rounds' medians against the pass with no change, and a reading taken beside another test's work is that test's reading too. It runs only where DISPATCH_BENCH_TIMING is set, which CI never sets, and the marker holds all the same: the rule is about what the test does when it runs, not how often it does.
func TestRelatedTermsRefreshTiming(t *testing.T) {
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	runner := benchtime.Open(t, os.Getenv(benchtime.DatabaseURLEnv))
	project := runner.Subjects().Project
	database := benchtime.OpenStore(t, os.Getenv(benchtime.DatabaseURLEnv))
	projects := refreshTimingProjects(t, database)

	before := mainRefreshPass(t, database, projects)
	t.Logf("one whole pass, the released full rebuild, %d projects: %v", len(projects), before)

	settling, settlingNote := refreshTimingPass(t, database, projects)
	t.Logf("the settling pass after the released rebuild, untimed by the protocol: %v (%s)", settling, settlingNote)

	noChange, noChangeNote := refreshTimingPass(t, database, projects)
	t.Logf("one whole pass, this build with no change: %v (%s)", noChange, noChangeNote)

	rounds := make([]time.Duration, 0, relatedTermsRefreshRounds)
	for round := range relatedTermsRefreshRounds {
		writeRefreshTimingRound(t, database, project, round)
		took, note := refreshTimingPass(t, database, projects)
		t.Logf("round %d, after %d writes to %s: %v (%s)",
			round+1, 5*relatedTermsRefreshWrites, project, took, note)
		rounds = append(rounds, took)
	}
	sorted := slices.Clone(rounds)
	slices.Sort(sorted)
	median := sorted[len(sorted)/2]
	t.Logf("the median of %d rounds of a hundred writes: %v; every round: %v",
		len(rounds), median, rounds)

	if noChange >= before {
		t.Errorf("a pass with no change took %v, not below the released whole pass at %v", noChange, before)
	}
	for round, took := range rounds {
		if took >= before {
			t.Errorf("round %d took %v, not below the released whole pass at %v", round+1, took, before)
		}
	}
}

func refreshTimingProjects(t *testing.T, database *store.Store) []string {
	t.Helper()
	projects, err := SearchTermStatsProjects(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read the projects: %v", err)
	}
	if len(projects) == 0 {
		t.Fatal("the database holds no project, so a refresh pass has nothing to count")
	}
	return projects
}

func refreshTimingPass(t *testing.T, database *store.Store, projects []string) (time.Duration, string) {
	t.Helper()
	ctx := context.Background()
	started := time.Now()
	changes, full := 0, 0
	for _, project := range projects {
		refreshed, err := refreshSearchTermStats(ctx, database.Pool, project)
		if err != nil {
			t.Fatalf("refresh %s's term statistics: %v", project, err)
		}
		changes += refreshed.Changes
		if refreshed.Mode == searchTermModeFull {
			full++
		}
	}
	took := time.Since(started)
	return took, fmt.Sprintf("%d items applied, %d of %d projects counted in full", changes, full, len(projects))
}

func mainRefreshPass(t *testing.T, database *store.Store, projects []string) time.Duration {
	t.Helper()
	started := time.Now()
	for _, project := range projects {
		runMainSearchTermStatsRebuild(t, database, project)
	}
	return time.Since(started)
}

func writeRefreshTimingRound(t *testing.T, database *store.Store, project string, round int) {
	t.Helper()
	ctx := context.Background()
	offset := round * relatedTermsRefreshWrites
	for _, write := range []struct{ what, statement string }{
		{"the title edits", `
			update issues set title = title || ' ' || $4::text
			 where key in (select i.key from issues i where i.project_key = $1
			                order by i.key limit $3 offset $2)`},
		{"the document versions", `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select v.artifact_id, max(v.number) + 1,
			       '# Bench round ' || $4::text || chr(10) || chr(10) ||
			       'The plateau ranges north and the rete needs cleaning.' || chr(10), '[]'
			  from artifact_versions v
			 where v.artifact_id in (select a.id from artifacts a
			                          where a.project_key = $1 and a.kind = 'doc'
			                          order by a.id limit $3 offset $2)
			 group by v.artifact_id`},
		{"the comments", `
			insert into comments (issue_key, author, body)
			select i.key, '{"kind":"user","id":"bench"}'::jsonb,
			       'Bench round ' || $4::text || ': the rete needs cleaning.'
			  from (select key from issues where project_key = $1 order by key limit $3 offset $2) i`},
		{"the asks", `
			insert into asks (issue_key, author, question)
			select i.key, '{"kind":"user","id":"bench"}'::jsonb,
			       'Bench round ' || $4::text || ': which quadrant do we keep?'
			  from (select key from issues where project_key = $1 order by key limit $3 offset $2) i`},
		{"the messages", `
			insert into messages (issue_key, author, body)
			select i.key, '{"kind":"user","id":"bench"}'::jsonb,
			       'Bench round ' || $4::text || ': the survey is booked.'
			  from (select key from issues where project_key = $1 order by key limit $3 offset $2) i`},
	} {
		tag, err := database.Pool.Exec(ctx, write.statement,
			project, offset, relatedTermsRefreshWrites, strconv.Itoa(round+1))
		if err != nil {
			t.Fatalf("round %d, write %s: %v", round+1, write.what, err)
		}
		if tag.RowsAffected() != relatedTermsRefreshWrites {
			t.Fatalf("round %d, %s wrote %d rows, want %d: %s has too few issues or documents for %d rounds",
				round+1, write.what, tag.RowsAffected(), relatedTermsRefreshWrites, project, relatedTermsRefreshRounds)
		}
	}
}
