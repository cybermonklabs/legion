//go:build testhooks

package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// issueListTimingLimit and issueListTimingOffset are the page the paged listing is measured
	// on: the first page of twenty, which is what the agent command line asks for and the size
	// the push-down was written for.
	issueListTimingLimit  = 20
	issueListTimingOffset = 0
)

// MeasureStatementTimings compares the current statements with their frozen baselines on
// the measurement database filled by dispatch-seed.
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
func MeasureStatementTimings(ctx context.Context, out io.Writer, databaseURL string) error {
	runner, err := benchtime.Connect(ctx, databaseURL, out)
	if err != nil {
		return err
	}
	defer runner.Close()
	var failures error
	record := func(err error) {
		if err != nil {
			failures = errors.Join(failures, err)
		}
	}
	subjects := runner.Subjects()
	baseline := oldSearchSQL()

	// The eight filters main's listing took, narrowed to the project and nothing else: the list a
	// dashboard opens. listIssues' arguments are those eight, the closed window, the `advances`
	// keys, the move read's gate and the two strings of the label filter's map, named here as the
	// request that asks for none of them, so both sides read the same rows; the listing's status
	// is a list where main's was one value, so each side is passed its own empty status.
	filters := []any{subjects.Project, "", "", nil, []string{}, false, []int16{}, false}
	listArguments := slices.Concat(filters, []any{nil, nil, []string{}, false, false, false, false, "", ""})
	listArguments[1] = []string{}
	record(runner.Pair("the issue list, unpaged",
		benchtime.Statement{SQL: mainListIssuesQuery, Args: filters},
		benchtime.Statement{SQL: listingTextsV1.walk.unpaged, Args: listArguments}))
	// The paged read's before side is the one text the release before this change had: it
	// answered a paged request by reading every matching issue, resolving all of them and
	// cutting the page in Go, so the push-down is measured against the read it replaced rather
	// than against itself.
	record(runner.Pair("the issue list, the first page of 20",
		benchtime.Statement{SQL: mainListIssuesQuery, Args: filters},
		benchtime.Statement{SQL: listingTextsV1.walk.paged,
			Args: slices.Concat(listArguments, []any{issueListTimingLimit, issueListTimingOffset})}))

	record(runner.Pair("the project list",
		benchtime.Statement{SQL: mainProjectList},
		benchtime.Statement{SQL: projectListQuery}))

	record(runner.Pair("agentLastActivity",
		benchtime.Statement{SQL: mainAgentLastActivityQuery, Args: []any{subjects.Sessions}},
		benchtime.Statement{SQL: agentLastActivityQuery, Args: []any{subjects.Sessions}}))

	record(runner.Pair("the issue's children",
		benchtime.Statement{SQL: mainIssueChildrenQuery, Args: []any{subjects.Issue}},
		benchtime.Statement{SQL: issueChildrenStatement, Args: []any{subjects.Issue}}))

	// Which side these three readings are is the schema's answer, not the statement's: their
	// text is the same on both databases, and what differs is whether the indexes a migration
	// of this release adds are there. The same answer chooses the document arm's branch below,
	// so it is read once.
	thisReleasesSchema, err := databaseHoldsDocumentSearch(ctx, runner)
	if err != nil {
		return errors.Join(failures, err)
	}
	oneSide := runner.After
	if !thisReleasesSchema {
		oneSide = runner.Before
	}
	record(oneSide("listIssueAsksQueryAll",
		benchtime.Statement{SQL: listIssueAsksQueryAll, Args: []any{subjects.Issue}}))
	record(oneSide("listIssueRootMessagesQuery",
		benchtime.Statement{SQL: listIssueRootMessagesQuery, Args: []any{subjects.Issue}}))
	record(oneSide("listArtifactAsksQueryOpen",
		benchtime.Statement{SQL: listArtifactAsksQueryOpen, Args: []any{subjects.AnchoredDocument}}))

	// Search is measured on the middling word: a word in a handful of items ranks almost
	// nothing, and the commonest word is a query nobody runs. The related-item check is measured
	// on all three at once, as its picker hands its stages the text's rarest words together.
	word := subjects.MediumWord
	searchArguments := []any{word, subjects.Project, searchDefaultLimit, firstTerm(word), headlineOptions,
		0, contracts.SearchKindDepth, searchFusionK}
	meaning := []any{subjects.QueryVector, searchMeaningFloor, subjects.EmbeddingModel}
	lexemes := []string{subjects.RareWord, subjects.MediumWord, subjects.CommonWord}
	// The weights are an idf order rather than a measured idf: the rank they decide costs the
	// same whatever the numbers are, and the check's own idf moves with the project's statistics.
	weights := []float64{2.5, 1.5, 0.5}
	quoted := make([]string, 0, len(lexemes))
	for _, lexeme := range lexemes {
		quoted = append(quoted, "'"+lexeme+"'")
	}
	lexemeQuery := strings.Join(quoted, " | ")
	relatedArguments := []any{lexemeQuery, subjects.Project, suggestionSearchDepth,
		subjects.RareWord, headlineOptions, 0, contracts.SearchKindDepth, searchFusionK}

	// Both meaning queries run under searchMeaningScan, which sets
	// hnsw.ef_search, hnsw.iterative_scan and client_connection_check_interval
	// (searchMeaningScan), so a measurement without them would be of a statement production never
	// runs. The server's own bound on the statement (searchStatementBound), which beginSearchScan
	// sets ahead of that list, is left out: a measurement has to read what a statement costs, and
	// the before side of this pair is the release whose cost this change is measured against - on
	// the 15 GB database its document arm alone spanned 8.8 s to 10.4 s - so a bound that ended it
	// at 15 s would report a cancelled statement in place of the number the pair exists to
	// compare.
	meaningSetup := searchMeaningScan
	searchMeaningArguments := slices.Concat(searchArguments, meaning)
	// Search's own two statements bind the search bar's filters and the issues a query names by
	// key beside the eight and eleven main binds (searchQueryArguments). Every one of them is
	// empty here, so the before and after texts are measured on the same subject.
	afterParameters := searchParameters{text: word, project: subjects.Project, limit: searchDefaultLimit, viewer: *model.ServerViewer}
	afterSearchArguments := searchQueryArguments(ctx, afterParameters)
	afterSearchMeaningArguments := slices.Concat(afterSearchArguments[:8], meaning, afterSearchArguments[8:])
	relatedKeywordArguments := slices.Concat(relatedArguments, []any{lexemes, weights})
	relatedMeaningArguments := slices.Concat(relatedArguments, meaning, []any{lexemes, weights})
	// The check's two statements each have a second shape, the one whose kinds CTE drops the
	// owners the check leaves out (relatedExcludedOwners), and that shape is the one every
	// write runs: relatedSearch runs it whenever the check excludes anything, and every
	// recording source names an owner (INFRA-1160). It is measured with the subject issue
	// excluded, as a create excludes the issue it is filing, and the owners are a non-empty
	// list of their own rather than nil: over a NULL array the filter is null of every row, and
	// `where not` would then drop the lot and measure a statement that reads nothing.
	excludedOwners := []any{[]string{"issue:" + subjects.Issue}}
	// The related check binds a credential that proves no author, then the caller's viewer and
	// the snippet-origin flag and cut (documentSearchSeen). Main's two related texts in the Before
	// branch bind none.
	relatedKeywordExcludingArguments := slices.Concat(relatedKeywordArguments, excludedOwners, documentSearchSeen())
	relatedMeaningExcludingArguments := slices.Concat(relatedMeaningArguments, excludedOwners, documentSearchSeen())
	// The probe is measured on a subject of its own, subjects.ProbeLexemes, the project's twenty
	// rarest words rather than the three the other statements are measured on. Twenty is the
	// list a question of a paragraph or two hands the picker, and rare is what it hands it: of
	// the text's words the picker probes live only those its statistics do not hold, the noise
	// and the too-common already dropped (pickRelatedTerms). On three words, and on the
	// project's commonest, every arm matches its first row at once, both texts read tens of
	// milliseconds whatever their plans are, and a committed "lower after" there decides
	// nothing. On twenty rare words the document arm is the statement's whole cost, which is
	// where the two texts differ: six runs of the pair on the 15 GB database spanned 8.8 s to
	// 10.4 s before and 19 ms to 31 ms after.
	//
	// Every write that runs the check excludes its own owner (relatedExclusion), so the probe is
	// measured with the subject issue excluded: with nothing excluded each arm's exists stops at
	// the first row it meets, which is not the statement production runs.
	probeArguments := []any{subjects.Project, subjects.ProbeLexemes, subjects.Issue, (*string)(nil)}

	// The five statements of search's document arm are measured as pairs on a database at this
	// release's schema: this release's text of the arm reads document_search, the release
	// before's reads a lateral over artifact_versions, and that schema holds both, so the two
	// texts run alternately on one connection and the runner fails a pair whose after median is
	// not below its before. A database migrated from the release before holds no
	// document_search (migration 20261101182447), so this release's text cannot run there at
	// all: each before text is measured alone instead, under the name it carries here, and the
	// reading to compare it with is this schema's own reading of the same before text, which
	// every pair below logs beside its after text. The two-commit run is therefore this one
	// test against two databases rather than a second harness. The two meaning statements are
	// the exception, and their names say so: this release deletes the whole-text rows four of
	// the older main's five meaning arms read, so that meaning text measures a statement whose
	// arms find nothing here, and the pair and report below take main's meaning text at
	// 497581c7 as their before side (search_oracle_test.go), under a name of its own. Those two
	// have no reading common to both schemas: a reader comparing by name across two commits
	// finds the older main's text under its own name on the old schema, and this schema's
	// readings under names that say which before text they are.
	if !thisReleasesSchema {
		record(runner.Before("searchQuery, keywords only",
			benchtime.Statement{SQL: baseline.searchKeyword, Args: searchArguments}))
		record(runner.Before("searchQueryMeaning",
			benchtime.Statement{SQL: baseline.searchMeaning, Args: searchMeaningArguments}))
		record(runner.Before("relatedKeywordQuery, the whole statement",
			benchtime.Statement{SQL: baseline.relatedKeyword, Args: relatedKeywordArguments}))
		record(runner.Before("relatedMeaningQuery, the whole statement", benchtime.Statement{
			SQL:   baseline.relatedMeaning,
			Args:  relatedMeaningArguments,
			Setup: meaningSetup,
		}))
		record(runner.Before("relatedProbeSQL",
			benchtime.Statement{SQL: mainRelatedProbeSQL, Args: probeArguments}))
		return failures
	}

	// A search of the present sends three statements in one transaction:
	// the bm25 read, over pgx's simple protocol with its values written into its text (readBM25),
	// the capped count (countBM25), and then its statement, which takes both answers as arguments.
	// So its side of each pair is that series (PairSeries), the read, the count and the statement in
	// turn, the statement bound to the read's and the count's answers on this database, read once
	// here (bm25ReadAnswered). The read runs under what searchParameters.readScan adds for this
	// scoped search of the present, the BM25 read's plan settings; the count after
	// searchBM25ReadPlanReset, which readBM25 sends after the read, and under what
	// searchParameters.countScan sets for this scoped search; and the page after searchCountWorkMemReset, at the
	// server's work_mem. The before side, which counts inside its one statement, runs at the count's
	// work_mem (countWorkMem), so the count compares under one setting and the after side's other
	// statements have no more memory than the before side's.
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return errors.Join(failures, fmt.Errorf("open the measurement database: %w", err))
	}
	defer database.Pool.Close()
	present := searchKinds(0).statements()
	engine, err := readSearchEngine(ctx, database.Pool, afterParameters.text)
	if err != nil {
		return errors.Join(failures, fmt.Errorf("read %q: %w", afterParameters.text, err))
	}
	if !afterParameters.namesProjects() {
		return errors.Join(failures, errors.New("the pairs measure a scoped search of the present, but afterParameters names no project"))
	}
	countWorkMem := afterParameters.countScan()
	afterPath, err := readSearchPath(ctx, database, afterParameters)
	if err != nil {
		return errors.Join(failures, err)
	}
	afterRead, _ := afterParameters.bm25Read(afterPath)
	read := benchtime.Statement{SQL: afterRead, Args: searchBM25ReadArguments(afterParameters, engine, present.bm25ReadNames[afterPath]),
		Setup: afterParameters.readScan(nil)}
	count := benchtime.Statement{SQL: present.bm25Count, Args: searchBM25CountArguments(afterParameters, engine),
		Setup: append([]string{searchBM25ReadPlanReset}, countWorkMem...)}
	countReset := []string{searchCountWorkMemReset}
	keywordArguments, err := readBM25MeasurementArguments(ctx, database, afterParameters, afterSearchArguments)
	if err != nil {
		record(err)
	} else {
		record(runner.PairSeries("searchQuery, keywords only",
			benchtime.Statement{SQL: baseline.searchKeyword, Args: searchArguments, Setup: countWorkMem},
			[]benchtime.Statement{read, count, {SQL: present.keyword, Setup: countReset, Args: keywordArguments}}))
	}
	// The before side is main's meaning statement at 497581c7 (mainAt4975SearchQueryMeaningScoped),
	// written out whole, not the older main's frozen meaning text: this release moved meaning
	// search to one vector per window and deletes the whole-text rows four of the older main's
	// five meaning arms read, so that text would measure a statement whose arms find nothing.
	// The older main's own text still measures the pre-release schema, in the Before branch
	// above, where the window kinds and the covers column do not exist. Main's text at 497581c7
	// binds the broadened run's two values beside this release's own, without the viewer or
	// snippet-origin parameters (mainAt4975Arguments).
	//
	// Both sides are the scoped shape: afterSearchMeaningArguments binds the subject's project,
	// and that is the statement search sends for one (runMeaningSearch, meaningProjectScope). Both
	// run under meaningSetup, as every meaning statement does, and the before side at countWorkMem;
	// the after side takes meaningSetup from searchParameters.readScan, as beginMeaningRead does for
	// a scoped search of the present, and sets the count's work_mem around the count alone.
	meaningRead := read
	meaningRead.Setup = afterParameters.readScan(meaningSetup)
	meaningArguments, err := readBM25MeasurementArguments(ctx, database, afterParameters, afterSearchMeaningArguments)
	if err != nil {
		record(err)
	} else {
		record(runner.PairSeries("searchQueryMeaning, main's at 497581c7",
			benchtime.Statement{SQL: mainAt4975SearchQueryMeaningScoped, Args: mainAt4975Arguments(afterSearchMeaningArguments, true),
				Setup: slices.Concat(meaningSetup, countWorkMem)},
			[]benchtime.Statement{meaningRead, count, {SQL: present.meaningScoped, Setup: countReset, Args: meaningArguments}}))
	}
	// relatedKeywordQuery and relatedMeaningQuery are gated on the document arm they share
	// rather than on either whole statement. The arm is the piece whose text differs, and it is
	// a fraction of a second of a statement of about ten, whose other four arms, fusion, page
	// and snippet are the same text on both sides: what the arm saves sits inside the run-to-run
	// spread of that unchanged remainder, and readings of the whole statement have come out both
	// ways round - on this database the after text read 10.9 s against the before text's 10.7 s
	// while its document arm read 160 ms against 287 ms. A pair over the whole statement would
	// therefore pass or fail on which way the machine drifted and would gate nothing, so what is
	// gated is the arm itself, both texts measured with the same subject on this database in the
	// smallest statement that runs one.
	//
	// The two statements are built from the same keyword legs, so that arm is one text and one
	// reading, measured once under a name that says whose it is: two gates over one text would
	// double the run and could disagree under the very spread above. Each whole statement is
	// reported beside it, both texts and no bound, which is the end-to-end number a reader of
	// the gate asks for next. The after side of each report is the excluding shape, the text a
	// write runs; each report's name is its before text's, which is what a reader lines up
	// against the Before branch's reading on the older schema.
	documentLegArguments := []any{lexemeQuery, subjects.Project, lexemes, weights, access.VisibilityArgument(*model.ServerViewer)}
	record(runner.Pair("the document arm relatedKeywordQuery and relatedMeaningQuery share",
		benchtime.Statement{
			SQL:  documentLegStatement(mainDocumentKeywordLeg(mainRelatedCoordinationRank), mainRelatedTermWeights),
			Args: documentLegArguments,
		},
		benchtime.Statement{
			SQL:  documentLegStatement(searchDocumentKeywordLeg(relatedCoordinationRank), relatedTermWeights),
			Args: documentLegArguments,
		}))
	record(runner.Report("relatedKeywordQuery, the whole statement",
		benchtime.Statement{SQL: baseline.relatedKeyword, Args: relatedKeywordArguments},
		benchtime.Statement{SQL: relatedKeywordExcludingQuery, Args: relatedKeywordExcludingArguments}))
	// The before side is main's scoped meaning statement at 497581c7, written out whole, which
	// binds the acting credential at $14 (documentSearchSeen), and the after side the scoped
	// excluding shape: relatedArguments binds the subject's project, which is what the check
	// sends such a call (relatedMeaningStatementFor).
	meaningBaseline := slices.Concat(relatedMeaningArguments, documentSearchSeen())
	record(runner.Report("relatedMeaningQuery, the whole statement, main's at 497581c7",
		benchtime.Statement{SQL: mainAt4975RelatedMeaningScopedQuery, Args: meaningBaseline[:len(meaningBaseline)-3],
			Setup: meaningSetup},
		benchtime.Statement{SQL: relatedMeaningScopedExcludingQuery, Args: relatedMeaningExcludingArguments, Setup: meaningSetup}))

	record(runner.Pair("relatedProbeSQL",
		benchtime.Statement{SQL: mainRelatedProbeSQL, Args: probeArguments},
		benchtime.Statement{SQL: relatedProbeSQL, Args: probeArguments}))

	// The newest event, the backlog move and the walk all read the priorities read's live
	// priorities and their relations, read once here through the pool on the measurement database.
	ids, keys, priorities, err := priorityReadSeed(ctx, out, database)
	if err != nil {
		return errors.Join(failures, err)
	}
	record(measurePriorityNewestEvent(ctx, out, runner, database, ids, keys, priorities))
	record(measureBacklogMoveAndMemberWalk(out, runner, ids, keys, priorities))
	return failures
}

// priorityNewestEventTiming names the pair of the priorities read's whole walking statement
// (priorityReadWalkQuery) against main's newest-event statement (mainPriorityNewestEventQuery),
// priorityKeyedWalkTiming the report of the newest event alone with its walk keyed, and
// mainKeyedWalkTiming the report of main's text with its walk keyed. Every other reading of the
// three carries one of the names as a prefix, and each name carries the first, so one -run
// pattern of the first selects them all.
const (
	priorityNewestEventTiming = "the priorities read's whole statement against main's newest event"
	priorityKeyedWalkTiming   = priorityNewestEventTiming + ", newest event alone with the walk keyed"
	mainKeyedWalkTiming       = priorityNewestEventTiming + ", main's text with the walk keyed"
)

// keyedWalkOverMainsNewestEventQuery is main's text (mainPriorityNewestEventQuery) with its
// walk keyed as priorityNewestEventKeyedWalkQuery keys it: it is built from that text's walk,
// keyedMemberTerms, and reads each member row's own issues row through issues_pkey by a lateral
// probe that `offset 0` keeps from being flattened. What it reads of events is main's own: a
// join of every event of each member row's issue, which the planner may hash, and the newest
// created_at of them under each priority. Beside main's text it measures what keying the walk
// alone saves, as priorityNewestEventKeyedWalkQuery beside the read's statement measures it over
// the read of one event of each member issue. Its own text is written out, as that text's is, for
// the same reason.
const keyedWalkOverMainsNewestEventQuery = `with recursive ` + keyedMemberTerms + `
	select m.priority, max(e.created_at)
	from members m
	cross join lateral (
		select i.key, i.project_key from issues i where i.key = m.key offset 0
	) i
	join events e on e.issue_key = i.key
	where (cardinality($3::text[]) = 0 or i.project_key = any($3::text[]))
	group by m.priority`

// measurePriorityNewestEvent measures the newest event under each priority over the arguments
// readPriorities binds for every live priority with no project named (ids, read by
// priorityReadSeed), with an empty project list beside them, never nil, which pgx would send as
// null; main's text and the texts with the walk keyed take the relations of those priorities as
// two arrays (keys and priorities) instead. database is a pool on the measurement database, which
// the rows are read through.
//
// The pair is main's text against the priorities read's walking statement
// (priorityReadWalkQuery), which reads the newest event among the parts of the whole body, timed
// (benchtime.Runner.Pair) and gated on the shared buffers of its top plan node under the plan
// made for its values and under the generic plan (benchtime.Runner.PairBuffers): the statement's
// gain is the events it no longer reads, and the top node's buffers are what a plan read on
// production shows on its top line.
// Two texts with the walk keyed are reported against main's text, each timed and read the same
// way with no bound: priorityNewestEventKeyedWalkQuery, which must answer the read's newest
// events, and keyedWalkOverMainsNewestEventQuery, which must answer main's. For each of the
// four texts under each plan the walk's share of the top node's buffers is logged
// (logNewestEventWalk), and so is each text with its sha256, which a run on production checks the
// text it runs against.
//
// main's text and the read's statement are also each run as a prepared statement seven times on
// one connection under the session's own plan_cache_mode, each execution explained, with its
// buffers and which plan it ran logged, and its whole plan from the sixth execution on
// (benchtime.Runner.ReportCachedPlans). That bounds nothing: it shows whether the probe of each
// member's event holds once Postgres may run its cached generic plan, which pgx's prepared
// statements reach from their sixth run.
func measurePriorityNewestEvent(ctx context.Context, out io.Writer, runner *benchtime.Measurement, database *store.Store, ids, keys, priorities []string) error {
	arguments := []any{keys, priorities, []string{}}
	texts := []struct{ name, sql, memberIssueSubplan string }{
		{"main's text (mainPriorityNewestEventQuery)", mainPriorityNewestEventQuery, ""},
		{"the priorities read's walking statement (priorityReadWalkQuery)", priorityReadWalkQuery, priorityMemberIssueCTE},
		{"the keyed-walk text (priorityNewestEventKeyedWalkQuery)", priorityNewestEventKeyedWalkQuery, ""},
		{"main's text with the walk keyed (keyedWalkOverMainsNewestEventQuery)", keyedWalkOverMainsNewestEventQuery, ""},
	}
	for _, text := range texts {
		fmt.Fprintf(out, "%s: %s, sha256 %x:\n%s\n", priorityNewestEventTiming, text.name, sha256.Sum256([]byte(text.sql)), text.sql)
	}
	mains := benchtime.Statement{SQL: mainPriorityNewestEventQuery, Args: arguments}
	reads := benchtime.Statement{SQL: priorityReadWalkQuery, Args: []any{ids, []string{}}}
	keyed := benchtime.Statement{SQL: priorityNewestEventKeyedWalkQuery, Args: arguments}
	mainsKeyed := benchtime.Statement{SQL: keyedWalkOverMainsNewestEventQuery, Args: arguments}

	failures := errors.Join(runner.Pair(priorityNewestEventTiming, mains, reads),
		runner.Report(priorityKeyedWalkTiming, mains, keyed),
		runner.Report(mainKeyedWalkTiming, mains, mainsKeyed))
	for _, keyedWalk := range []struct {
		name, text, wantName string
		want                 func() (map[string]time.Time, error)
	}{
		{priorityKeyedWalkTiming, priorityNewestEventKeyedWalkQuery, "the priorities read's walking statement", func() (map[string]time.Time, error) {
			return readPriorityNewestEvents(ctx, database, priorityReadWalkQuery, ids, []string{})
		}},
		{mainKeyedWalkTiming, keyedWalkOverMainsNewestEventQuery, "main's text", func() (map[string]time.Time, error) {
			return readNewestEventTimes(ctx, database, mainPriorityNewestEventQuery, keys, priorities, []string{})
		}},
	} {
		want, err := keyedWalk.want()
		if err != nil {
			failures = errors.Join(failures, fmt.Errorf("%s: %w", keyedWalk.name, err))
			continue
		}
		got, err := readNewestEventTimes(ctx, database, keyedWalk.text, keys, priorities, []string{})
		if err != nil {
			failures = errors.Join(failures, fmt.Errorf("%s: %w", keyedWalk.name, err))
			continue
		}
		fmt.Fprintf(out, "%s answers %d priorities, and the text with the walk keyed %d\n", keyedWalk.wantName, len(want), len(got))
		if len(want) == 0 {
			failures = errors.Join(failures, fmt.Errorf("%s answers no priority over the %d relations, so the comparison holds nothing", keyedWalk.wantName, len(keys)))
		}
		if !maps.EqualFunc(got, want, time.Time.Equal) {
			failures = errors.Join(failures, fmt.Errorf("the text with the walk keyed answers\n%v\nwant %s's\n%v", got, keyedWalk.wantName, want))
		}
	}
	mainBuffers, readBuffers, err := runner.PairBuffers(priorityNewestEventTiming, mains, reads)
	failures = errors.Join(failures, err)
	keyedBuffers, err := runner.ReportBuffers(priorityKeyedWalkTiming, mainBuffers, keyed)
	failures = errors.Join(failures, err)
	mainsKeyedBuffers, err := runner.ReportBuffers(mainKeyedWalkTiming, mainBuffers, mainsKeyed)
	failures = errors.Join(failures, err)
	for index, buffers := range []benchtime.Buffers{mainBuffers, readBuffers, keyedBuffers, mainsKeyedBuffers} {
		for _, plan := range buffers.Plans() {
			if len(plan.Plan) != 0 {
				failures = errors.Join(failures, logNewestEventWalk(out, texts[index].name, texts[index].memberIssueSubplan, plan))
			}
		}
	}
	return errors.Join(failures, runner.ReportCachedPlans(priorityNewestEventTiming, mains, reads))
}

// priorityReadSeed reads what the priorities read binds for every live priority with no project
// named: the live priorities (prioritystore.List), and their relations as the read's own seed
// term reads them (priorityCorpusSeed), the pair of arrays main's text and the texts with the
// walk keyed take. It logs how many of each it read. A database that holds no relation fails the
// measurement, since every statement over the relations would then read nothing.
func priorityReadSeed(ctx context.Context, out io.Writer, database *store.Store) (ids, keys, priorities []string, err error) {
	ids, err = readLivePriorityIDs(ctx, database)
	if err != nil {
		return nil, nil, nil, err
	}
	keys, priorities, err = readPriorityCorpusSeed(ctx, database, ids)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(keys) == 0 {
		return nil, nil, nil, fmt.Errorf("the database holds %d live priorities and no advances relation of one, so every statement over the priorities read's relations reads nothing; is it the database cmd/dispatch-seed filled?", len(ids))
	}
	fmt.Fprintf(out, "the priorities read's seed: %d live priorities and %d advances relations, with no project named\n", len(ids), len(keys))
	return ids, keys, priorities, nil
}

// backlogMoveTiming names the group of the readings of the backlog move (backlogMoveLateral)
// without and with events_backlog_moves, in the second fault and in the listing with ?moved=true,
// and of each walk over the members alone, main's and the walk keyed through issues_parent_key.
// Each reading is a subtest of the group, so one -run pattern of the group's name selects them
// all. The other four names are those of the readings, and each reading of a top node's buffers
// carries the name of its reading as a prefix. The keyed walk's name carries main's walk's as a
// prefix too, so one -run pattern of memberWalkTiming selects both walks.
const (
	backlogMoveTiming     = "the backlog move and the walk over the members"
	backlogFaultTiming    = "the second fault, without and with events_backlog_moves"
	backlogListingTiming  = "the listing with ?moved=true, without and with events_backlog_moves"
	memberWalkTiming      = "the walk over the members alone"
	keyedMemberWalkTiming = memberWalkTiming + ", keyed through issues_parent_key"
)

// memberWalkQuery is the walk over the members of each priority alone (priorityMemberTerms),
// which both statements of the priorities read descend through, from the relations they read of
// the live priorities ($1), with a count over the members in place of what each statement reads
// of them.
var memberWalkQuery = `with recursive ` + priorityMemberTerms + `
	select count(*) from members`

// keyedMemberWalkQuery is the walk keyed through issues_parent_key alone: keyedMemberTerms, the
// walk of priorityNewestEventKeyedWalkQuery, with the count over the members that
// memberWalkQuery ends with. Each of the two texts is its walk and that count. The keyed walk
// takes the relations as two arrays, which it reads by their subscripts, where memberWalkQuery
// reads them from the tuple log, and its `members` is not materialized, where memberWalkQuery's
// is, so the two readings differ in the step, in the read of the relations and in that fence.
const keyedMemberWalkQuery = `with recursive ` + keyedMemberTerms + `
	select count(*) from members`

// measureBacklogMoveAndMemberWalk measures, in the group backlogMoveTiming:
//
//   - the second fault of the priorities read's walking statement (priorityReadWalkQuery), over
//     the arguments readPriorities binds for every live priority with no project named (ids,
//     read by priorityReadSeed), as the newest event is measured;
//   - the listing with ?moved=true (listingTextsV1.walk.unpaged), over the arguments the listing
//     route binds for `?project=<the largest project>&moved=true` (listIssues): the project of the
//     subjects, the empty status list, no parent, no updated_since, the empty label list, open
//     false, the empty priority list, the unset priority false, no closed window, the empty
//     advances list, advances=none and advances=any false, moved true and own false;
//   - each walk over the members alone: main's (memberWalkQuery), which both statements of the
//     read take, over the live priorities, and the walk keyed through issues_parent_key
//     (keyedMemberWalkQuery), over their relations as two arrays (keys and priorities).
//
// Each of the first two is a pair whose two sides are one text. The before side drops
// events_backlog_moves in its measuring transaction, which every reading rolls back, so it reads as
// on the schema of main, and the after side reads through the index. Each pair is gated on its top
// plan node's shared buffers under the plan made for its values and under the generic plan
// (benchtime.Runner.PairBuffers): the gain is the events the lateral no longer reads. Each is
// timed within the bound of benchtime.Runner.PairWithin, and not as a pair whose after side must
// be faster: the lateral is a small part of each statement's work, so its gain can sit inside the
// run-to-run spread of the rest of the statement, and a slower statement is still a regression.
// The second fault runs the lateral once for each issue it lists, after the walk that finds them,
// and the listing runs it for a page of every row of a project.
//
// Neither walk has a before side. Each is timed alone (benchtime.Runner.After), and its top node's
// shared buffers under each plan are logged (benchtime.Runner.AfterBuffers), which are its buffer
// reads for each call. The two walks are read under the same two plans and by the same timing, so
// each reading compares with the other directly; nothing here bounds either. Each text is logged
// with its sha256.
func measureBacklogMoveAndMemberWalk(out io.Writer, runner *benchtime.Measurement, ids, keys, priorities []string) error {
	project := runner.Subjects().Project
	fmt.Fprintf(out, "%s: %s: the listing of project %s, with no other filter, and moved true\n", backlogMoveTiming, backlogListingTiming, project)
	for _, text := range []struct{ name, sql string }{
		{backlogFaultTiming + ": priorityReadWalkQuery", priorityReadWalkQuery},
		{backlogListingTiming + ": listingTextsV1.walk.unpaged", listingTextsV1.walk.unpaged},
		{memberWalkTiming + ": memberWalkQuery", memberWalkQuery},
		{keyedMemberWalkTiming + ": keyedMemberWalkQuery", keyedMemberWalkQuery},
	} {
		fmt.Fprintf(out, "%s, sha256 %x:\n%s\n", text.name, sha256.Sum256([]byte(text.sql)), text.sql)
	}
	withoutIndex := []string{dropBacklogMoveIndex}
	var failures error
	for _, read := range []struct {
		name, sql string
		arguments []any
	}{
		{backlogFaultTiming, priorityReadWalkQuery, []any{ids, []string{}}},
		{backlogListingTiming, listingTextsV1.walk.unpaged, projectListingArguments(project, true)},
	} {
		before := benchtime.Statement{SQL: read.sql, Args: read.arguments, Setup: withoutIndex}
		after := benchtime.Statement{SQL: read.sql, Args: read.arguments}
		failures = errors.Join(failures, runner.PairWithin(read.name, []benchtime.Statement{before}, []benchtime.Statement{after}))
		_, _, err := runner.PairBuffers(read.name, before, after)
		failures = errors.Join(failures, err)
	}
	for _, walk := range []struct {
		name, sql string
		arguments []any
	}{
		{memberWalkTiming, memberWalkQuery, []any{ids}},
		{keyedMemberWalkTiming, keyedMemberWalkQuery, []any{keys, priorities}},
	} {
		statement := benchtime.Statement{SQL: walk.sql, Args: walk.arguments}
		failures = errors.Join(failures, runner.After(walk.name, statement), runner.AfterBuffers(walk.name, statement))
	}
	return failures
}

// logNewestEventWalk logs the walk's share of plan's top-node buffers: the buffers of the plan of
// newestEventWalkCTE, which descends from the stated issues to every member, and the buffers of
// the reads of issues that read each member's own row. Where memberIssueSubplan is non-empty (the
// priorities read's statement, whose subplan is priorityMemberIssueCTE), those are the reads
// inside that subplan alone: the statement reads issues outside the walk for other parts too -
// the first fault's scan of the open issues in flight, issueAdvancesTerms' climb from the listed
// rows of the second fault and that fault's own climb (priorityBacklogTerms) - and none of those
// is a member's row. The read's walk steps through the children term
// (priorityMemberChildrenCTE), a CTE beside the walk whose only reader is the walk's own CTE
// Scan, so that term's one scan of issues runs under the walk and its buffers are counted in
// the walk's share here; what the share leaves out of the walk is each member's own issues row,
// which is counted beside it.
// Where memberIssueSubplan is empty (main's text and the keyed walks), every
// read of issues outside the walk reads a member's row: in the keyed walk the probes through
// issues_pkey, and in main's walk its join to issues. A node's buffers count every node under it,
// so a CTE's are its own top node's. A plan with no one plan of the walk, or with no one plan of
// memberIssueSubplan where one is named, fails the test, since its share would then be read off
// nothing.
func logNewestEventWalk(out io.Writer, text, memberIssueSubplan string, plan benchtime.PlanBuffers) error {
	var top analyzedNode
	if err := json.Unmarshal(plan.Plan, &top); err != nil {
		return fmt.Errorf("read the plan of %s under %s: %w", text, plan.Mode, err)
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
		return fmt.Errorf("%s under %s holds %d plans of %s, want one:\n%s", text, plan.Mode, walks, newestEventWalkCTE, plan.Explained)
	}
	if memberIssueSubplan != "" && memberIssues != 1 {
		return fmt.Errorf("%s under %s holds %d plans of %s, want one:\n%s", text, plan.Mode, memberIssues, memberIssueSubplan, plan.Explained)
	}
	share := func(buffers int64) string {
		if plan.Shared() == 0 {
			return "no share of none"
		}
		return strconv.FormatFloat(100*float64(buffers)/float64(plan.Shared()), 'f', 1, 64) + "%"
	}
	_, err := fmt.Fprintf(out, "%s: %s under %s reads %d shared buffers at its top node; the walk over the members (%s) reads %d of them (%s), each member's own issues row %d (%s), and the two together %d (%s)\n",
		priorityNewestEventTiming, text, plan.Mode, plan.Shared(), newestEventWalkCTE, walk, share(walk),
		members, share(members), walk+members, share(walk+members))
	return err
}

// documentLegStatement is the smallest statement that runs one keyword document arm and nothing
// else: the check's own q, the term weights the arm's rank reads, the arm as a CTE of its own,
// and a count over it. Both sides of the measurement are built by this one function, from the
// arm and the term weights of the release that arm belongs to, so the two readings differ in
// the arm and in nothing else.
//
// q is materialized, as the two statements this arm is taken from materialize it by reading it
// from each of their five arms. Inlined, which is what Postgres does to a query CTE one arm
// reads, the tsquery becomes a constant the planner can take the arm's selectivity from, and
// the arm is then run under a plan neither statement runs.
//
// A count asks for no rank, so the reading is of the rows the arm finds and of the joins that
// decide them, which is what this change moved; the rank over those rows is one expression,
// the same on both sides. The term weights are still each side's own, since the arm's text
// reads them.
//
// The parameters are numbered for this statement rather than for the check's, whose $3 and $5
// to $8 only the parts left out here read: Postgres cannot parse a statement whose parameters
// have a gap, having no type for the one nothing reads. q.term is a literal for the same
// reason, no arm reading it.
//
// q's other columns are relatedQOpener's: no issue named by key, search's three filters, each
// as no filter at all, and the server's viewer, which sees every project. This release's arm
// reads the three filters (searchRowFilters) and the viewer (searchReadable), and main's reads
// none of them, so both sides run over the one q the check's own statements open with.
//
// Parameters: $1 the tsquery, $2 the project, $3 the chosen lexemes, $4 their idf, $5 the viewer.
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

// databaseHoldsDocumentSearch answers whether the database under measurement holds
// document_search (migration 20261101182447), which is what decides how the five document-arm
// statements are measured: a database migrated from the release before this change runs only
// that release's text of them, and a database at this release's schema runs both texts. The
// table is read from the catalogue rather than from a caught error, so a statement that fails
// for its own reason still fails the run.
func databaseHoldsDocumentSearch(ctx context.Context, runner *benchtime.Measurement) (bool, error) {
	var present bool
	if err := runner.Conn().QueryRow(ctx, `
		select exists (
			select 1 from information_schema.tables
			where table_schema = current_schema() and table_name = 'document_search'
		)
	`).Scan(&present); err != nil {
		return false, fmt.Errorf("read whether this database holds document_search: %w", err)
	}
	return present, nil
}
