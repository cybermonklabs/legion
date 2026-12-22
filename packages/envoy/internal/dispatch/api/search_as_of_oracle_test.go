// search_as_of_oracle_test.go holds a search at a past time to main's, the frozen oracle
// (cutMainMeaningQuery), on newCutReadsCorpus's fixture, whose tied, positive vectors give real
// responses: TestASearchAtACutKeepsMainsWindowsAndAnswers holds each meaning arm's walk, every
// stage after it, every routed page and each arm's reads to main's by the rules of the walk's
// acceptance (search_as_of_walk_rules_test.go), and
// TestASearchAtACutReadsNoMoreThanMainWhenNearestItemsFail holds each arm's walk and its reads to
// main's. Rule 6 holds the blocks each arm reads under the head's statement at a cut to the blocks
// the same arm reads under main's statement of the same search at the same cut, both measured in
// the same run (cutReadsCostProblems). It holds the fixtures each test adds, and the reads of each
// side's statement those tests compare.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// cutMainMeaningQuery is main 5b6049e0's retained-walk reference less its document and comment
// meaning arms. Its frozen walks and row/change tests keep the acceptance rules from comparing the
// head to itself. Version reads, filters, projections and the ranked page are shared; visibility
// and ask/message updated_since tests remain independent on each side. Main's message arm is the
// reference of the moved posts' arm (searchAsOfMovedCommentArm): main found a moved post by
// meaning through its message_block windows, which the mirror keeps equal to the copies the head
// reads, so its rows, written as the comment kind's, are what the head's must be
// (cutMainMovedMessage). The result oracle of main's production text is frozen separately in
// search_oracle_test.go.
func cutMainMeaningQuery(versions store.TextVersions, ranksFirst bool, scope meaningProjectScope) string {
	return searchQOpener(12, false) + searchAsOfVersions(versions, ranksFirst, searchMeaningSeenParam, 0) +
		cutMainMeaningBody(searchAsOfLiteral(versions), ranksFirst, scope, "", searchMeaningSeenParam, 0)
}

func cutMainMeaningBody(cut string, ranksFirst bool, scope meaningProjectScope, exclude string, seen int, kinds searchKinds) string {
	project := meaningOneProjectJoined.candidateProject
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
                 and `+refs.VisibleKind("issue", "i.key", searchParam(seen))+
			project("i.project_key")+searchRowFilters("i.status", "i.created_by", "i.updated_at", searchSince), "limit $7") + `
),
` + searchMeaningIssueProjection
	askThen := cutMainRowThen(false, "asks", "present_ask", "k", "id", cutMainAskUnchangedAfter("present_ask", cut),
		"id", "issue_key", "artifact_id", "block_artifact_id", "block_id", "author", "anchor", "edited_at", "created_at")
	ask := `meaning_ask_candidates as (
  select w.kept->>'issue_key' as issue_key, (w.kept->>'artifact_id')::uuid as artifact_id,
         (w.kept->>'block_artifact_id')::uuid as block_artifact_id, w.kept->'anchor' as anchor, w.item as id,
         w.kept->>'block_id' as block_id, w.window_id, w.covers, w.kept->>'issue_title' as issue_title,
         w.kept->>'issue_status' as issue_status, w.kept->>'owner_project' as owner_project, w.kept->>'owner_slug' as owner_slug,
         w.kept->>'owner_name' as owner_name, (w.kept->>'updated_at')::timestamptz as updated_at, w.distance
    from ` + cutMainWindows("ask_part", cut, windowItemUUID, scope,
		`jsonb_build_object('issue_key', k.issue_key, 'artifact_id', k.artifact_id, 'block_artifact_id', k.block_artifact_id,
                   'anchor', k.anchor, 'block_id', `+askBlockNodeSQL+`, 'issue_title', i.title, 'issue_status', i.status,
                   'owner_project', p.key, 'owner_slug', a.slug, 'owner_name', a.name, 'updated_at', coalesce(i.updated_at, k.created_at))`, `
                from public.asks present_ask`+askThen+`
                join `+searchAsOfVersionThen("ask", "k", cut)+` on true
                left join public.issues present_issue on present_issue.key = k.issue_key`+issueThen(true)+`
                left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
                left join projects p on p.key = a.project_key, q
               where present_ask.id = `+windowItemUUID+`
                 and v.body = present_ask.question || ' ' || ask_search_suffix(present_ask.options, present_ask.answer)
                 and `+refs.VisibleKind("ask", "k.id::text", searchParam(seen))+
			project("coalesce(i.project_key, p.key)")+searchRowFilters("i.status", "k.author", "coalesce(k.edited_at, k.created_at)", searchSince), searchWindowLimit) + `
),
` + searchMeaningAskProjection
	arms := kinds | searchMeaningUnindexedKinds
	var moved string
	var comments []string
	if kinds&(1<<searchCommentKind) == 0 {
		moved, comments = cutMainMovedMessage(cut, scope, seen, issueThen), []string{"meaning_moved_message"}
	}
	// main's member meaning_projects stays, unread: only the removed arms read it.
	return "meaning_projects as materialized (select p.key from projects p),\n" +
		joinMeaningSearchArms(arms, [...]string{issue, "", "", ask}) + moved +
		searchMeaningRankedPage(searchAsOfKeywordLegs(cut, ranksFirst, kinds), searchFusedSQL, exclude, searchAsOfTexts, searchAsOfShown, seen, arms, comments)
}

// cutMainMovedMessage is main's message arm at the cut, a timestamptz literal, as 58ea4e37's
// oracle wrote it, with seen the acting credential's parameter and issueThen the issue arm's read
// of an issue at the cut. Two parts differ from main's text. Its rows are written as the comment
// kind's, each window id under its comment twin's owner key, since the head answers a moved post
// as the comment with its id. A post's version at the cut is read of either kind, as the head's arm
// reads it (store.TextVersionKinds): main read the version its own keyword fill wrote under kind
// message, and this build's fill writes a base message's versions under kind comment.
func cutMainMovedMessage(cut string, scope meaningProjectScope, seen int, issueThen func(bool) string) string {
	project := meaningOneProjectJoined.candidateProject
	messageThen := cutMainRowThen(false, "messages", "present_message", "m", "id", cutMainMessageUnchangedAfter("present_message", cut),
		"id", "issue_key", "author", "edited_at", "created_at")
	return `meaning_message_candidates as (
  select w.kept->>'issue_key' as issue_key, w.item as id, w.window_id, w.covers, w.kept->>'issue_title' as issue_title,
         w.kept->>'issue_status' as issue_status, (w.kept->>'updated_at')::timestamptz as updated_at, w.distance
    from ` + cutMainWindows("message_block", cut, windowItemUUID, scope,
		`jsonb_build_object('issue_key', m.issue_key, 'issue_title', i.title, 'issue_status', i.status, 'updated_at', i.updated_at)`, `
                from public.messages present_message`+messageThen+`
                join lateral (
                  select n.body, n.project_key from public.search_text_versions n
                   where n.kind in ('message', 'comment') and n.id = m.id::text and n.started_at <= `+cut+`
                   order by n.event_seq desc limit 1
                ) v on true
                join public.issues present_issue on present_issue.key = m.issue_key`+issueThen(false)+`, q
               where present_message.id = `+windowItemUUID+`
                 and present_message.deleted_at is null and v.body = present_message.body
                 and `+refs.VisibleKind("message", "m.id::text", searchParam(seen))+
			project("i.project_key")+searchRowFilters("i.status", "m.author", "coalesce(m.edited_at, m.created_at)", searchSince), searchWindowLimit) + `
),
meaning_moved_message as (
  select distinct on (meaning_message_candidates.id) 'comment' as kind, 'meaning' as list, issue_key, null::uuid, null::uuid, id::text, null::text,
         regexp_replace(window_id, '^message/', 'comment/'), covers,
         issue_title, issue_status, null::text, null::text, null::text, updated_at,
         false, ` + searchMeaningSimilarity + ` as r
    from meaning_message_candidates where ` + searchMeaningSimilarity + ` >= $10
   order by meaning_message_candidates.id, r desc, window_id
),
`
}

func cutMainWindows(kind, cut, item string, scope meaningProjectScope, kept, check, limit string) string {
	walk := ""
	if scope == meaningOneProject {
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

// Frozen event lists keep the oracle's change tests independent of the head's asof package.
const (
	cutMainAskStateList     = `('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed')`
	cutMainMessageStateList = `('message.created', 'message.answered', 'message.edited', 'message.deleted')`
)

// cutMainAskUnchangedAfter is main's test that the newest state event of the ask whose present
// row the alias ask names is the same at the cut cut (a timestamptz literal) as now: the ask has a
// state event at or before the cut, and none after it. It is false for an ask with no state event.
// Its `e.created_at > '-infinity'`, which every event passes, is what proves the predicate of
// events_ask_state, `created_at is not null`, to the planner.
func cutMainAskUnchangedAfter(ask, cut string) string {
	return `coalesce((select bool_and(e.created_at <= ` + cut + `)
		from public.events e
		where e.payload->>'id' = ` + ask + `.id::text and e.type in ` + cutMainAskStateList + ` and e.created_at > '-infinity'), false)`
}

// cutMainMessageUnchangedAfter is main's test that the message whose present row the alias
// message names reads the same at the cut cut (a timestamptz literal) as the messages shadow reads
// it then: its row was made at or before the cut, and no state event of it began after the cut. A
// message with no state event passes.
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
// (cutReadsArmBlocks). Counting whole arms includes both the ordered walk and the tests of windows
// that fail before the LIMIT. It runs the cases of cutReadsEachCase: no item, one in twenty and one
// in two changed after the cut, each for every reader and for a reader who may see few. With
// nothing changed and every reader, it plants the two controls of rule 6 that read every arm
// (cutControlReadsMainAsHead, with its own control of a read of one block planted in each arm,
// cutControlReadsPlantedRead; cutControlReadsExtraScan), and in each case the control that makes
// the issue arm's check twice (cutControlReadsDoubledCheck).
func TestASearchAtACutReadsNoMoreThanMainWhenNearestItemsFail(t *testing.T) {
	t.Parallel()
	built := newCutReadsCorpus(t, cutReadsCounts, false)
	database, cut := built.database, built.cut
	// The search of the corpus's project, the one with the most issues, as alice, whose model ($11)
	// is the stand-in embedder's identity, under which the corpus's windows are embedded.
	args := searchMeaningQueryArguments(asof.WithCut(t.Context(), cut), searchParameters{text: searchAtCutQuery, project: built.project, limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}, queryVector(), (&fakeEmbedder{}).Identity())
	liveSQL, err := asof.Bind(searchAsOfMeaningScopedQuery(store.TextVersions{Cut: cut.Time()}, true, 0), cut)
	if err != nil {
		t.Fatal(err)
	}
	mainSQL, err := asof.Bind(cutMainMeaningQuery(store.TextVersions{Cut: cut.Time()}, true, meaningOneProject), cut)
	if err != nil {
		t.Fatal(err)
	}
	live, main := explaintest.Statement{SQL: liveSQL, Args: withMovedArguments(args)}, explaintest.Statement{SQL: mainSQL, Args: args}
	raw := cutWalkRawCounts(t, database, cut, live)
	cutReadsEachCase(t, database, func(t *testing.T, c cutReadsCase) {
		label := c.label()
		kinds := searchKindsAsked(searchMeaningUnindexedKinds)
		cutWalksHold(t, database, raw, main, cutWalkSides(t, database, live, kinds), cutWalkSides(t, database, main, kinds), label)
		headReads, mainReads := cutReadsHold(t, database, live, main, label)
		if c.every == 0 && !c.few {
			cutControlReadsMainAsHead(t, database, main, mainReads, label)
			cutControlReadsExtraScan(t, database, live, mainReads, label)
		}
		cutControlReadsDoubledCheck(t, database, live, headReads, label)
	})
}

// TestASearchAtACutKeepsMainsWindowsAndAnswers holds a search at a past time to main's, the frozen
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
// kind stand at the front of each arm's list, and one_ask_crosses_cap, where one ask holds more
// windows at one vector than the ask arm's list has room for behind its tie group
// (cutReadsCrossingFixture). Each adds an ask of no issue on a document of the project searched
// (cutReadsDocumentAsk), original adds an issue row with no whole-issue event in that project with
// a moved post and three asks on it and one in another project with one ask on it
// (cutReadsEventlessIssue), and each takes its cut at the
// database's now after its own writes, all of it once, in a template of the scenario's own
// (cutScenarioFilled). Each runs the cases of cutReadsEachCase: no item, one in twenty and one in
// two changed after the cut, each for every reader and for a reader who may see few. The cases of
// a scenario run one after another, each in a copy of the scenario's template of its own, in which
// it makes every write cutReadsEachCase makes in its one database before that case, in the same
// order (cutReadsCaseChanges), and no case writes into another's. A case's copy, its pools and its
// servers go when the case ends, so each scenario holds one case's database and connections at a
// time: a PostgreSQL backend keeps the memory its largest statement took until its connection
// closes, and the twelve cases set up beside each other held 84 backends of up to 285 MiB each,
// past the 3 GiB a test server may have.
//
// In each case it holds the search of the project searched (searchAsOfMeaningScopedQuery against
// main's meaningOneProject) by rules 1 to 5 (cutSearchHolds) and by rule 6 (cutReadsHold).
// In original each case holds three searches more by rules 1 to 6, each a case of its own: the
// search that names no project (searchAsOfMeaningQuery against main's meaningEveryProject), whose
// ask arm keeps every post in its item map; and two searches of the project
// narrowed by a filter (cutReadsFilters), one by the status most of its issues hold, whose arms
// read each issue's status at the cut (searchAsOfIssueStatus), and one by an updated_since that
// some posts pass and some fail, whose post arms read each post's written time at the cut
// (searchAsOfWrittenSince). In the status search, every case for both readers also holds the
// head's issue arm to reading at least one version and fewer versions than the windows it
// checks (cutReadsVersionHolds): row filters must run before the version read, even under a plan
// of main that reads a version for every window and so lets the old order pass rule 6.
// In original the search of the project searched is a case of its own too, naming_the_project, and
// the four searches of a case run beside each other: each only reads the case's database, which
// no other case reads or changes, and each routes its pages through a server of its own
// (cutSearch.routes), so that the statements a route sends, and the rows its meaning search
// scanned, are its own.
// With nothing changed and every reader, it plants the controls of rules 1, 2 and 5 in original
// (cutControlTies, cutControlPage) and those of rules 3 and 4 in one_ask_crosses_cap
// (cutControlCrossing), and requires there that main's ask arm holds the run of one owner
// that crosses the limit, so that the scenario cannot stop testing rule 3 unseen; in each scenario
// it requires that the ask arm keeps the ask of no issue on both sides (cutKeepsDocumentAsk) and
// plants the two controls of rule 6 on the search of the project searched
// (cutControlReadsMainAsHead, cutControlReadsExtraScan); and in original it requires that each
// side keeps of the eventless issues' posts what main's test keeps (cutKeepsEventlessIssuePosts),
// and plants the control of the ask arm's and the moved posts' arm's tests that a post's issue
// exists at the cut (cutControlEventlessIssue) and, on each of the two filtered searches, the
// control of the ask arm's status and updated_since filters (cutControlPostFilters). There, too,
// it holds the ask arm of
// the search of the project searched as the route sends it before the embeddings project_key fill
// is done (searchAsOfMeaningQuery with $2 set against main's meaningEveryProject, cutSearchAt with
// filled false), and requires that each side keeps the other project's issue's ask
// (cutBeforeFillKeepsOtherProjectAsk), with a control that plants a head's ask map whose project
// test reads the project of the ask's issue alone, else its document's (cutControlBeforeFill). In
// the status search, it plants the control that reads the issue's version for every window before
// the arm's filters and fails unless the version-read checker finds it (cutControlReadsVersion).
// In each case, each scenario plants the control of the read count that makes the issue arm's
// check twice on the search of the project searched (cutControlReadsDoubledCheck).
//
// The undegraded-page assertion has its own control, once in one_ask_crosses_cap with nothing
// changed and every reader: cutControlDegradedPage holds the meaning statement behind a table
// lock until its 100 ms share ends it, and requires cutRoutedPageCheck to report meaning_timeout.
func TestASearchAtACutKeepsMainsWindowsAndAnswers(t *testing.T) {
	t.Parallel()
	for _, crossing := range []bool{false, true} {
		t.Run(cutScenarioName(crossing), func(t *testing.T) {
			t.Parallel()
			for _, c := range cutReadsCases() {
				t.Run(c.name(), func(t *testing.T) {
					holdCutCase(t, crossing, c)
				})
			}
		})
	}
}

// cutScenarioName is the name of the scenario of TestASearchAtACutKeepsMainsWindowsAndAnswers that
// crossing selects: one_ask_crosses_cap, whose one ask holds more windows at one vector than the
// ask arm's list has room for (cutReadsCrossingFixture), where it is set, and original where it is
// not.
func cutScenarioName(crossing bool) string {
	if crossing {
		return "one_ask_crosses_cap"
	}
	return "original"
}

// holdCutCase is case c of TestASearchAtACutKeepsMainsWindowsAndAnswers in the scenario crossing
// selects (cutScenarioName, cutReadsEachCase), in a copy of the scenario's template of its own
// (cutScenarioFilled): it reads what the scenario wrote (readCutScenario), builds each search of
// the case at the scenario's cut from what it reads of the database before any case's write, as
// the scenario read it once before its first case (cutSearchAt, cutReadsFilters), makes the writes
// cutReadsEachCase makes before the case (cutReadsCaseChanges), and holds each search to main's
// as the test says.
func holdCutCase(t *testing.T, crossing bool, c cutReadsCase) {
	database := storetest.OpenFilled(t, cutScenarioFilled(t, crossing))
	project := readCutReadsCorpus(t, database).project
	written := readCutScenario(t, database, crossing)
	cut, documentAsk, eventless := written.cut, written.documentAsk, written.eventless
	embedder := &fakeEmbedder{vectors: map[string][]float32{searchAtCutQuery: queryVector()}}
	// The server's pool records each statement it sends, so every routed page's own SQL and
	// arguments are read back (searchStatementSent) rather than assumed, and its meaning search
	// hands over the rows that statement answered (cutScans).
	newRoutes := func() cutServer {
		statements := &statementCounter{}
		handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
			store: database, tracer: statements, embedder: embedder, cutStatementBound: cutRoutedStatementBound,
		})
		scans := &cutScans{}
		served.searchScanned = scans.record
		return cutServer{handler: handler, served: served, statements: statements, scans: scans}
	}
	// The model ($11) each statement binds: the route binds its embedder's identity, and the
	// corpus's windows are embedded under the stand-in embedder's (newCutReadsCorpus).
	identity := embedder.Identity()
	alice := model.Actor{Kind: "user", ID: "alice"}
	// What alice may read, as the route resolves it for her browser (actingViewer): the
	// routed pages bind it, so the statements they are held to bind it too.
	aliceSees, err := access.Resolve(t.Context(), database.Pool, model.BrowserActor("alice"))
	if err != nil {
		t.Fatalf("resolve what alice may read: %v", err)
	}
	controls := c.every == 0 && !c.few
	scoped := cutSearchAt(t, database, cut, identity, "",
		searchParameters{text: searchAtCutQuery, project: project, limit: searchDefaultLimit, who: alice, viewer: aliceSees}, true)
	scoped.routes = newRoutes()
	var others, filtered []cutSearch
	var beforeFill cutSearch
	if !crossing {
		status, since := cutReadsFilters(t, database, project, cut)
		writtenSince := cutSearchAt(t, database, cut, identity, "updated_since",
			searchParameters{text: searchAtCutQuery, project: project, since: &since, limit: searchDefaultLimit, who: alice, viewer: aliceSees}, true)
		filtered = []cutSearch{
			cutSearchAt(t, database, cut, identity, "status_"+status,
				searchParameters{text: searchAtCutQuery, project: project, status: status, limit: searchDefaultLimit, who: alice, viewer: aliceSees}, true),
			writtenSince,
		}
		others = append([]cutSearch{cutSearchAt(t, database, cut, identity, "naming_no_project",
			searchParameters{text: searchAtCutQuery, limit: searchDefaultLimit, who: alice, viewer: aliceSees}, true)}, filtered...)
		// The searches of a case run beside each other, so each further search routes its pages
		// through a server of its own, whose pool records its statements alone and whose meaning
		// search hands over its rows alone.
		for at := range others {
			others[at].routes = newRoutes()
		}
		if controls {
			beforeFill = cutSearchAt(t, database, cut, identity, "before_fill",
				searchParameters{text: searchAtCutQuery, project: project, limit: searchDefaultLimit, who: alice, viewer: aliceSees}, false)
		}
	}
	cutReadsCaseChanges(t, database, c)
	label := cutScenarioName(crossing) + " " + c.label()
	holdScoped := func(t *testing.T) {
		arms, pages := cutSearchHolds(t, database, cut, scoped, label)
		switch {
		case controls && crossing:
			ask := arms["ask"]
			if _, _, found := cutWalkCrossing(ask.main, ask.limit); !found {
				t.Errorf("%s: main's ask arm holds no run of one owner that crosses the limit of %d: the scenario no longer tests rule 3",
					label, ask.limit)
			}
			cutControlCrossing(t, ask)
			cutControlDegradedPage(t, database, embedder, cut, scoped, label)
		case controls:
			for _, kind := range searchKindsAsked(searchMeaningUnindexedKinds) {
				cutControlTies(t, arms[kind])
			}
			cutControlPage(t, pages[0])
			cutKeepsEventlessIssuePosts(t, database, scoped, arms, eventless, label)
			cutControlEventlessIssue(t, database, scoped, arms, eventless, cut, label)
			beforeFillAsk := cutBeforeFillKeepsOtherProjectAsk(t, database, beforeFill, eventless, label)
			cutControlBeforeFill(t, database, beforeFill, beforeFillAsk, eventless, label)
		}
		headReads, mainReads := cutReadsHold(t, database, scoped.live, scoped.main, label)
		if controls {
			cutKeepsDocumentAsk(t, arms["ask"], documentAsk, label)
			cutControlReadsMainAsHead(t, database, scoped.main, mainReads, label)
			cutControlReadsExtraScan(t, database, scoped.live, mainReads, label)
		}
		cutControlReadsDoubledCheck(t, database, scoped.live, headReads, label)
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
			caseLabel := label + " " + other.name
			arms, _ := cutSearchHolds(t, database, cut, other, caseLabel)
			statusFiltered := other.query.Get("status") != ""
			if controls && slices.ContainsFunc(filtered, func(search cutSearch) bool { return search.name == other.name }) {
				cutControlPostFilters(t, database, other, arms, cut, caseLabel)
			}
			if controls && statusFiltered {
				cutControlReadsVersion(t, database, other.live, cut, caseLabel)
			}
			headReads, _ := cutReadsHold(t, database, other.live, other.main, caseLabel)
			if statusFiltered {
				cutReadsVersionHolds(t, headReads, "issue", caseLabel)
			}
		})
	}
}

// cutScenarioFilled is the template the cases of a scenario of
// TestASearchAtACutKeepsMainsWindowsAndAnswers copy, one_ask_crosses_cap where crossing is set
// and original where it is not: newCutReadsCorpus's corpus with its tie group
// (cutReadsCorpusFilled), and on it the scenario's writes through a server of its own that stops
// before the Fill returns (newStoppableTestServer): in each scenario the ask of no issue
// (cutReadsDocumentAsk), then in one_ask_crosses_cap the ask whose windows cross the ask arm's
// limit, and the cut after it (cutReadsCrossingFixture), and in original the issue rows
// with no whole-issue event (cutReadsEventlessIssue) and the cut at the database's now after them
// (cutReadsCutNow). It records the cut and what it wrote (recordCutScenario) for each case to read
// back from its copy (readCutScenario). The first case to ask builds it, so the scenario writes
// once, and t is that case, which fails where the build fails.
func cutScenarioFilled(t *testing.T, crossing bool) storetest.Filled {
	corpus := cutReadsCorpusFilled(t, cutReadsCounts, true)
	return storetest.Filled{Key: fmt.Sprintf("%s, one_ask_crosses_cap %t (cutScenarioFilled)", corpus.Key, crossing), From: &corpus,
		Fill: func(_ context.Context, database *store.Store) error {
			project := readCutReadsCorpus(t, database).project
			embedder := &fakeEmbedder{vectors: map[string][]float32{searchAtCutQuery: queryVector()}}
			handler, _, served, stop := newStoppableTestServer(t, testServerOptions{store: database, embedder: embedder})
			defer stop()
			written := cutScenarioWrites{documentAsk: cutReadsDocumentAsk(t, database, handler, served, embedder, project)}
			if crossing {
				written.cut = cutReadsCrossingFixture(t, database, handler, embedder, project)
			} else {
				written.eventless = cutReadsEventlessIssue(t, database, handler, served, embedder, project)
				written.cut = cutReadsCutNow(t, database)
			}
			stop()
			recordCutScenario(t, database, written)
			return nil
		}}
}

// cutScenarioWrites is what a scenario's Fill wrote (cutScenarioFilled): its cut, the ask of no
// issue, and in original the issue rows with no whole-issue event with their posts.
type cutScenarioWrites struct {
	cut         asof.Cut
	documentAsk string
	eventless   cutEventlessIssue
}

// cutScenarioTable is the table of a scenario's template that holds what the scenario wrote, one
// row a name (recordCutScenario). Autovacuum is off for it, as for every other table of the corpus
// (buildCutReadsCorpus).
const cutScenarioTable = "corpus.cut_scenario"

// cutScenarioCut is the name cutScenarioTable holds the scenario's cut under, in the cut's own
// form (asof.Cut.String, read back by asof.ParseCut).
const cutScenarioCut = "cut"

// cutScenarioTexts is each field of written but its cut by its name in cutScenarioTable. It is the
// one binding of names to fields: recordCutScenario writes each field under its name and
// readCutScenario reads each name back into its field, so the two cannot name a field apart.
func cutScenarioTexts(written *cutScenarioWrites) map[string]*string {
	return map[string]*string{
		"document_ask": &written.documentAsk, "issue": &written.eventless.issue,
		"message": &written.eventless.message, "no_block": &written.eventless.noBlock,
		"block_here": &written.eventless.blockHere, "block_elsewhere": &written.eventless.blockElsewhere,
		"other_issue": &written.eventless.otherIssue, "other_ask": &written.eventless.otherAsk,
	}
}

// recordCutScenario writes written into cutScenarioTable of database, a scenario's template.
func recordCutScenario(t *testing.T, database *store.Store, written cutScenarioWrites) {
	t.Helper()
	named := map[string]string{cutScenarioCut: written.cut.String()}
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

// readCutScenario is what the scenario wrote into the template database copies (recordCutScenario),
// one_ask_crosses_cap where crossing is set, failing the test on a name it lacks: the cut and
// the ask in each scenario, and the rest in original.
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
	written := cutScenarioWrites{cut: cut}
	for name, text := range cutScenarioTexts(&written) {
		if named[name] == "" && (!crossing || name == "document_ask") {
			t.Fatalf("%s holds no %s: %v", cutScenarioTable, name, named)
		}
		*text = named[name]
	}
	return written
}

// cutSearch is one search of TestASearchAtACutKeepsMainsWindowsAndAnswers at its cut: name, which
// names its case where it is one of a case's further searches; query, the parameters its routed
// request sends (cutRoutedPages); routes, the server whose route serves those requests; live, the
// head's statement the route sends for it, bound to the cut, with the arguments the route binds;
// main, the frozen oracle's statement of the same scope with those arguments (cutMainMeaningQuery),
// which rules 1 to 6 hold live to; and raw, the counts of its walks' windows before any test
// (cutWalkRawCounts).
type cutSearch struct {
	name       string
	query      url.Values
	routes     cutServer
	live, main explaintest.Statement
	raw        map[string]map[string]int
}

// cutServer is a server of the scenario's database that routes a search's pages: its handler, the
// server, the counter its pool records each statement it sends in (searchStatementSent), and the
// copies of the answers its meaning search scanned (cutScans).
type cutServer struct {
	handler    http.Handler
	served     *server
	statements *statementCounter
	scans      *cutScans
}

// cutScans keeps a copy of each answer its server's meaning search scanned (server.searchScanned):
// the rows the route's own meaning statement answered, read by the production scanner, before the
// route stamps and decorates them in place. Each copy is a round trip through JSON, the form rule
// 5 compares (cutResponseRows), so nothing the route writes after the scan reaches it.
type cutScans struct {
	mu      sync.Mutex
	scanned []cutScan
}

// cutScan is one answer cutScans copied, or the error that copying it gave.
type cutScan struct {
	response displaymodel.SearchResponse
	err      error
}

func (s *cutScans) record(response displaymodel.SearchResponse) {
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

// one answers the one copy kept since the last reset, failing the test unless exactly one was kept
// and copied, label naming the page.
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

// cutSearchAt is the search parameters names at cut (cutSearch), whose windows are embedded with
// identity, as the route sends it where filled is what the route read of the embeddings
// project_key fill (meaningStatementAtACut): searchAsOfMeaningScopedQuery for a search that names a
// project once the fill is done, and searchAsOfMeaningQuery, whose walks read every project's
// cutMainMeaningQuery of the same walk, meaningOneProject or meaningEveryProject, reading the posts
// as the route's does (ranksFirstAtACut), with the same arguments, and raw counts the windows of
// every project where the walk reads every project's (cutWalkRawCounts, given no project). The
// head's binds the moved posts' arm's two arguments last, the path of each project as the route
// reads them (movedArgumentsAsRouted), so its moved posts are the ones main's message arm reads.
func cutSearchAt(t *testing.T, database *store.Store, cut asof.Cut, identity, name string, parameters searchParameters, filled bool) cutSearch {
	t.Helper()
	versions := store.TextVersions{Cut: cut.Time()}
	parameters.versions = &versions
	statement, _ := meaningStatementAtACut(parameters, filled, nil)
	query, scope := url.Values{"q": {parameters.text}}, meaningEveryProject
	if parameters.project != "" {
		query.Set("project", parameters.project)
		if filled {
			scope = meaningOneProject
		}
	}
	if parameters.status != "" {
		query.Set("status", parameters.status)
	}
	if parameters.since != nil {
		query.Set("updated_since", parameters.since.Format(time.RFC3339Nano))
	}
	live, err := asof.Bind(statement, cut)
	if err != nil {
		t.Fatalf("bind the head's statement of %s to the cut: %v", query.Encode(), err)
	}
	main, err := asof.Bind(cutMainMeaningQuery(versions, parameters.ranksFirstAtACut(), scope), cut)
	if err != nil {
		t.Fatalf("bind main's statement of %s to the cut: %v", query.Encode(), err)
	}
	args := searchMeaningQueryArguments(asof.WithCut(t.Context(), cut), parameters, queryVector(), identity)
	search := cutSearch{name: name, query: query,
		live: explaintest.Statement{SQL: live, Args: movedArgumentsAsRouted(t, database, parameters, args)}, main: explaintest.Statement{SQL: main, Args: args}}
	walked := withMovedArguments(args)
	if scope == meaningEveryProject {
		walked[cutArgProject] = ""
	}
	search.raw = cutWalkRawCounts(t, database, cut, explaintest.Statement{SQL: live, Args: walked})
	return search
}

// movedArgumentsAsRouted is arguments, a meaning statement's list but the moved posts' arm's two,
// with those two after them as the route binds them for parameters (readMovedCommentPlan): the
// path of each project the search reads that its viewer may read, as the copies stand now, which
// is what the route reads at the present and at a cut alike.
func movedArgumentsAsRouted(t *testing.T, database *store.Store, parameters searchParameters, arguments []any) []any {
	t.Helper()
	served := &server{}
	plan, err := served.readMovedCommentPlan(t.Context(), database.Pool, parameters.viewer,
		parameters.readableProjects(), !parameters.namesProjects())
	if err != nil {
		t.Fatalf("read the moved posts' paths of the search of %q: %v", parameters.project, err)
	}
	return append(slices.Clone(arguments), movedCommentArguments(plan.paths)...)
}

// cutSearchHolds holds search at cut to main's by rules 1 to 5 of the walk's acceptance, label
// naming the case: rules 1 to 4 and the fixture's condition for every arm (cutWalksHold); rule 5
// for each arm's representative windows, ranked, legs, legs_unique, fused, totals (cutStageReads),
// every routed page whole with its Dispatch-As-Of-Absent (cutRoutedPages) and the full reachable
// sequence; and, on every routed page, undegraded hits its reader may see, with real hits above
// the unchanged floor on the first (cutRoutedPages). Each side's walks, stages and full reachable
// sequence come from one run of that side's statement (cutSideReadOf): the head's unpaged
// (cutUnpaged), and main's with its page over every reachable row (cutEveryRow), whose rows are
// main's page at each routed page's offset (cutRoutedPages). Those rows are main's unpaged rows as
// well: each form reads every row of legs_unique joined to fused through the same final select,
// in its one total order. It answers each arm's walks, by kind, and the routed pages, on which the
// caller plants its controls.
func cutSearchHolds(t *testing.T, database *store.Store, cut asof.Cut, search cutSearch, label string) (map[string]cutWalkArm, []cutRoutedPage) {
	t.Helper()
	head, main := cutSideReadOf(t, database, cutUnpaged(t, search.live)), cutSideReadOf(t, database, cutEveryRow(search.main))
	arms := cutWalksHold(t, database, search.raw, search.main, head.sides, main.sides, label)
	for _, kind := range searchKindsAsked(searchMeaningUnindexedKinds) {
		cutStageHolds(t, fmt.Sprintf("%s representative windows of the %s arm", label, kind),
			arms[kind].head.representativeRows(), arms[kind].main.representativeRows())
	}
	for at, stage := range cutStageReads {
		cutStageHolds(t, label+" "+stage.name, head.stages[at], main.stages[at])
	}
	pages := cutRoutedPages(t, database, search.routes, cut, search.live, main.rows, search.query, label)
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

// cutStageRead is one stage of a meaning statement that rule 5 holds (cutSearchHolds): name, which
// names it in a problem; relation, a select over a relation of the statement's WITH list; and
// order, the order its rows are read in.
type cutStageRead struct{ name, relation, order string }

// cutStageReads is the stages after the walk that rule 5 holds in cutSearchHolds, in the order it
// holds them. The ask columns the head leaves null (owner_artifact_id, artifact_id, block_id,
// owner_project, owner_slug, owner_name) are display-only, read for the page from the shadows
// (searchAsOfShown), and stay out of these reads.
var cutStageReads = []cutStageRead{
	{"ranked", "(select kind, list, id, r, pos, window_id, covers, own, updated_at from ranked)", "kind, list, pos, id"},
	{"legs", "(select kind, list, id, r, pos, window_id, covers, own, updated_at from legs)", "kind, list, pos, id"},
	{"legs_unique", "(select kind, id, covers, updated_at from legs_unique)", "kind, id"},
	{"fused", "(select kind, id, score, own_lead from fused)", "kind, id"},
	{"totals", "(select total, reachable from totals)", "total, reachable"},
}

// cutSideRead is what one run of a side's statement gives (cutSideReadOf): each meaning arm's
// walk and representative windows, by kind; the rows of each of cutStageReads, in its order; and
// the statement's rows as the production scanner reads them.
type cutSideRead struct {
	sides  map[string]cutWalkSide
	stages [][]string
	rows   displaymodel.SearchResponse
}

// cutSideReadOf runs statement, a meaning statement at a cut, once under the meaning scan's
// settings, and answers what that run gives (cutSideRead): its rows, read by the production
// scanner (cutScanResponse), and each meaning arm's walk and representative windows (cutWalkArrays)
// and each of cutStageReads' rows (cutRelationSelect), from the same run, since each run plans and
// runs again the arms and legs that every walk, stage and row is built from. Those reads are one
// column more of the final select, a JSON array of each read's rows in turn, which only the row
// that row_number() over () numbers 1 carries, and the scanner reads the rows without that column
// (cutTrailingRows).
func cutSideReadOf(t *testing.T, database *store.Store, statement explaintest.Statement) cutSideRead {
	t.Helper()
	kinds := searchKindsAsked(searchMeaningUnindexedKinds)
	sql, selects := cutWalkArrays(t, statement.SQL, kinds)
	for _, stage := range cutStageReads {
		selects = append(selects, cutRelationSelect(stage.relation, stage.order))
	}
	arrays := make([]string, len(selects))
	for at, read := range selects {
		arrays[at] = "to_jsonb(array(" + read + "))"
	}
	// The final select is the outer one over the page row (searchPageAndTailReading), which at a
	// cut answers no list columns, so its columns end at p.capped.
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
	return read
}

// cutReadArrays runs statement, whose one row is columns arrays of text, under the meaning scan's
// settings (runSearchStatement), and answers each array, an empty list for an empty one.
func cutReadArrays(t *testing.T, database *store.Store, statement explaintest.Statement, columns int) [][]string {
	t.Helper()
	read := make([][]string, columns)
	targets := make([]any, columns)
	for at := range read {
		targets[at] = &read[at]
	}
	rows := 0
	runSearchStatement(t, t.Context(), database, statement.SQL, statement.Args, searchScanSettings(searchMeaningScan, time.Minute),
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

// cutReadsChangeEveries is the cases of a fixture by what changed after the cut, in the order
// cutReadsEachCase runs them: no item, one in twenty and one in two (cutReadsChangeEvery).
var cutReadsChangeEveries = []int{0, 20, 2}

// cutReadsCase is one case of a fixture (cutReadsSchedule): every, the share of items changed
// after the cut, one in every and none where it is zero (cutReadsChangeEvery), and few, whether the
// case's reader may see few items (cutReadsFewItems) rather than every one. The reader is a bool
// and not a name, so no misspelt reader can stand for neither and turn off the checks a case makes
// for every reader.
type cutReadsCase struct {
	every int
	few   bool
}

// cutReadsCasesOf is the cases of every, in the order cutReadsSchedule runs them: every reader,
// then a reader who may see few.
func cutReadsCasesOf(every int) []cutReadsCase {
	return []cutReadsCase{{every: every}, {every: every, few: true}}
}

// cutReadsCases is every case of a fixture, in the order cutReadsSchedule runs them
// (cutReadsChangeEveries, cutReadsCasesOf).
func cutReadsCases() []cutReadsCase {
	var cases []cutReadsCase
	for _, every := range cutReadsChangeEveries {
		cases = append(cases, cutReadsCasesOf(every)...)
	}
	return cases
}

// reader is c's reader as its subtest and its labels name it: all for every reader, few for a
// reader who may see few.
func (c cutReadsCase) reader() string {
	if c.few {
		return "few"
	}
	return "all"
}

// name is the name of c's subtest: changed_1_in_<every>/<reader>.
func (c cutReadsCase) name() string {
	return fmt.Sprintf("changed_1_in_%d/%s", c.every, c.reader())
}

// label is c as a failure names it: changed=1/<every> reader=<reader>.
func (c cutReadsCase) label() string {
	return fmt.Sprintf("changed=1/%d reader=%s", c.every, c.reader())
}

// cutReadsEachCase runs run as a subtest of t, named by its case (cutReadsCase.name), for each case
// of the fixture in database, in cutReadsSchedule's order, after the writes it makes before that
// case.
func cutReadsEachCase(t *testing.T, database *store.Store, run func(t *testing.T, c cutReadsCase)) {
	t.Helper()
	cutReadsSchedule(t, database, func(c cutReadsCase) bool {
		t.Run(c.name(), func(t *testing.T) { run(t, c) })
		return true
	})
}

// cutReadsSchedule makes in database, a fixture, the writes of each case in turn and calls
// visit at each case once its writes are made, in this order: no item, one in twenty and one in
// two changed after the cut (cutReadsChangeEveries, cutReadsChangeEvery, whose changes stay for
// the cases after them), each for every reader and then for a reader who may see few
// (cutReadsCasesOf; cutReadsFewItems, whose nodes it writes before that case and removes again
// after it). It stops at the case where visit answers false, with that case's writes made and
// nothing after them. cutReadsEachCase runs the cases in one database by it, and
// cutReadsCaseChanges makes one case's writes in a copy of its own by it, so both make the same
// writes in the same order.
func cutReadsSchedule(t *testing.T, database *store.Store, visit func(c cutReadsCase) bool) {
	t.Helper()
	for _, every := range cutReadsChangeEveries {
		if every > 0 {
			cutReadsChangeEvery(t, database, every)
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

// cutReadsCaseChanges makes in database, a copy of a fixture as no case has changed it, every
// write cutReadsEachCase makes in its one database before it runs case c
// (cutReadsSchedule): the change of each case up to c's every, and the nodes of the reader who may
// see few, written before each case of that reader and removed again after each that comes before
// c. The removals count: each leaves graph_nodes and its indexes as large as they grew, and main's
// arms probe graph_nodes for each window they test (refs.VisibleKind), so the blocks main's
// statement reads in a case, which rule 6 holds the head's to, are those it reads after the earlier
// cases' writes, and a copy without them holds the head to fewer blocks than the case's own
// database does.
func cutReadsCaseChanges(t *testing.T, database *store.Store, c cutReadsCase) {
	t.Helper()
	reached := false
	cutReadsSchedule(t, database, func(at cutReadsCase) bool {
		reached = at == c
		return !reached
	})
	if !reached {
		t.Fatalf("cutReadsEachCase runs no case %s", c.name())
	}
}

// Mutate only the inputs compared with the present. Present item rows, events and embeddings
// stay fixed, so the cut must skip changed items rather than searching new vectors.
func cutReadsChangeEvery(t *testing.T, database *store.Store, every int) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		update public.search_text_versions set body = body || ' (then)'
		where hashtext(id) % $1 = 0 and body not like '% (then)'`, every); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), "vacuum analyze public.search_text_versions"); err != nil {
		t.Fatal(err)
	}
}

// Fixture-only nodes: Carol may see all of them, but Alice may see about one in ten. The
// sentinel belongs to this test's private database and identifies only rows this helper wrote.
func cutReadsFewItems(t *testing.T, database *store.Store, few bool) {
	t.Helper()
	if !few {
		if _, err := database.Pool.Exec(t.Context(), `delete from graph_nodes where source_event = -7`); err != nil {
			t.Fatal(err)
		}
	} else {
		for _, part := range []struct{ kind, from string }{
			{"issue", "select key as id from public.issues"},
			{"artifact", "select ref_key as id from public.artifacts"},
			{"comment", "select id::text from public.comments"},
			{"ask", "select id::text from public.asks"},
			{"message", "select id::text from public.messages"},
		} {
			if _, err := database.Pool.Exec(t.Context(), `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				select $1, s.id, $1, case when hashtext('visibility:' || s.id) % 10 = 0 then 'project' else 'author' end,
				       'live', now(), '{"kind":"user","id":"carol"}'::jsonb, -7
				  from (`+part.from+`) s on conflict (kind, id) do nothing`, part.kind); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := database.Pool.Exec(t.Context(), "vacuum analyze public.graph_nodes"); err != nil {
		t.Fatal(err)
	}
}

// cutWalkLimit is the window limit of the arm of kind: contracts.SearchKindDepth for the issue arm,
// its $7, and searchWindowCandidates for every other arm (searchWindowLimit).
func cutWalkLimit(kind string) int {
	if kind == "issue" {
		return contracts.SearchKindDepth
	}
	return searchWindowCandidates
}

// The positions of the arguments of a meaning statement these tests read
// (searchMeaningQueryArguments): of searchQueryBase's, the project ($2), the page's limit ($3), the
// offset ($6) and the depth of each kind's list and of the issue arm's limit ($7,
// contracts.SearchKindDepth); then the query's vector ($9) and the model ($11).
const (
	cutArgProject = 1
	cutArgLimit   = 2
	cutArgOffset  = 5
	cutArgDepth   = 6
	cutArgVector  = 8
	cutArgModel   = 10
)

// Positional names avoid the unnamed and duplicate column names in the ask/message projections.
const cutMeaningColumns = "kind, list, issue_key, owner_artifact_id, artifact_id, id, block_id, window_id, covers, " +
	"issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at, own, r"

// cutWalksHold holds the walk of each meaning arm on the head's side, heads, to its walk on main's,
// mains, each as one run of its side's statement gives it (cutWalkSides, cutSideReadOf), by rules 1
// to 4 of the walk's acceptance and the fixture's condition (cutWalkRules): it logs each arm's
// counts, where its eligible windows come from and each place where either side's list breaks
// distance order (cutWalkOrderBreaks), which fails nothing, and fails the test on each problem the
// rules find. raw is cutWalkRawCounts' for the fixture, main is main's statement, and label names
// the case. It answers each arm it holds, by kind, for the checks after it.
func cutWalksHold(t *testing.T, database *store.Store, raw map[string]map[string]int, main explaintest.Statement, heads, mains map[string]cutWalkSide, label string) map[string]cutWalkArm {
	t.Helper()
	kinds := searchKindsAsked(searchMeaningUnindexedKinds)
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

// cutWalkArmOf reads the meaning arm of kind in live, the head's statement, and in main: each
// side's walk and representative windows, from one run of that side's statement (cutWalkSides),
// and the eligible windows both share (cutWalkArmOfSides), from raw, the arm's counts before any
// test.
func cutWalkArmOf(t *testing.T, database *store.Store, raw map[string]int, live, main explaintest.Statement, kind string) cutWalkArm {
	t.Helper()
	kinds := []string{kind}
	return cutWalkArmOfSides(t, database, raw, main, kind, cutWalkSides(t, database, live, kinds)[kind], cutWalkSides(t, database, main, kinds)[kind], nil)
}

// cutWalkArmOfSides is the meaning arm of kind whose walks and representative windows head and
// mainSide hold, the head's side and main's, with the eligible windows both share
// (cutWalkEligible), from raw, the arm's counts before any test, and main, main's statement.
// unlimited is main's walk of the arm without its limit where a caller already read it for the
// same mainSide (cutWalkArm.unlimited), and nil where it did not.
func cutWalkArmOfSides(t *testing.T, database *store.Store, raw map[string]int, main explaintest.Statement, kind string, head, mainSide cutWalkSide, unlimited []string) cutWalkArm {
	t.Helper()
	arm := cutWalkArm{kind: kind, limit: cutWalkLimit(kind), head: head, main: mainSide}
	eligible, unlimited := cutWalkEligible(t, database, main, kind, arm.limit, raw, unlimited, arm.head.rows, arm.main.rows)
	arm.head.eligible, arm.main.eligible, arm.unlimited = eligible, eligible, unlimited
	return arm
}

// cutWalkSides is what statement gives each retained meaning arm of kinds, by kind, as
// cutWalkWindows and cutWalkRepresentatives read one arm: its walk and its representative windows
// (cutWalkArrays), every arm's read from one run of statement, since each run plans the whole
// statement again.
func cutWalkSides(t *testing.T, database *store.Store, statement explaintest.Statement, kinds []string) map[string]cutWalkSide {
	t.Helper()
	var arrays []string
	statement.SQL, arrays = cutWalkArrays(t, statement.SQL, kinds)
	for at, array := range arrays {
		arrays[at] = "array(" + array + ")"
	}
	return cutWalkSidesOf(t, kinds, cutReadArrays(t, database, cutReading(t, statement, "select "+strings.Join(arrays, ", ")), len(arrays)))
}

// cutWalkArrays is sql readied to read the walk of each meaning arm of kinds (cutWalkRead), and
// for each kind in turn the select of its walk and the select of its representative windows
// (cutWalkRepresentativesOf), the selects cutWalkSidesOf reads back. Raising a walk into the
// statement's WITH list moves no stage: each stage is a member of that list and reads the arms
// as before.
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

// cutWalkSidesOf is each meaning arm of kinds, by kind, from read, the rows of cutWalkArrays'
// selects for kinds in their order: its walk (cutWalkDistancesRead) and its representative
// windows (cutWalkByOwner).
func cutWalkSidesOf(t *testing.T, kinds []string, read [][]string) map[string]cutWalkSide {
	t.Helper()
	sides := make(map[string]cutWalkSide, len(kinds))
	for at, kind := range kinds {
		sides[kind] = cutWalkSide{rows: cutWalkDistancesRead(t, kind, read[2*at]), representatives: cutWalkByOwner(t, kind, read[2*at+1])}
	}
	return sides
}

// cutWalkWindows is the rows the walk of the meaning arm of kind in statement keeps (cutWalkRead),
// read under the meaning scan's settings (cutReadStrings).
func cutWalkWindows(t *testing.T, database *store.Store, statement explaintest.Statement, kind string) []string {
	t.Helper()
	var walk string
	statement.SQL, walk = cutWalkRead(t, statement.SQL, kind)
	return cutWalkDistancesRead(t, kind, cutReadStrings(t, database, cutReading(t, statement, walk)))
}

// cutWalkRead is sql, a meaning statement, readied to read the walk of the meaning arm of kind, and
// the select that reads it: the rows the walk keeps, in the walk's own order, each its window's
// identity and, after a colon, its exact distance as distance::text gives it (float8's shortest
// exact form). An issue window's identity is its id, the issue's key, and every other window's is
// its id and, after a colon, its covers.
//
// The head's ask and message candidates join issues after their MATERIALIZED walk, which loses
// the walk's order. Reading that member directly preserves it. The oracle's candidates and both
// issue candidates select straight from their walks.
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

// cutWalkDistancesRead is rows, the rows of the walk of the meaning arm of kind (cutWalkRead),
// failing the test on a row whose distance is missing or does not read as a number.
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

// The opener identifies a walk that must be read before its candidates join the kept issues.
func cutWalkOpener(kind string) string {
	return "meaning_" + kind + "_candidates as (\n  with meaning_" + kind + "_walk as materialized ("
}

// cutWalkTest is the test of the window kind of the meaning arm of kind in its walk, as
// searchAsOfWindows and cutMainWindows write it.
func cutWalkTest(kind string) string {
	return "x.kind = '" + searchMeaningArmKinds[kind] + "' and x.embedding is not null"
}

// Hoisting the head's ask/message walk makes it readable without its later issue join, while
// leaving the walk's text and materialization unchanged.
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

// cutWalkRepresentatives is the representative window of each item of the meaning arm of kind in
// statement (cutWalkRepresentativesOf), by its owner (cutWalkByOwner).
func cutWalkRepresentatives(t *testing.T, database *store.Store, statement explaintest.Statement, kind string) map[string]string {
	t.Helper()
	return cutWalkByOwner(t, kind, cutReadStrings(t, database, cutReading(t, statement, cutWalkRepresentativesOf(kind))))
}

// cutWalkRepresentativesOf is the select that reads the representative window of each item of the
// meaning arm of kind: the row meaning_<kind> gives the item, its kind, id, window_id, covers and r,
// as JSON, by id (cutRelationSelect).
func cutWalkRepresentativesOf(kind string) string {
	return cutRelationSelect("(select kind, id, window_id, covers, r from meaning_"+kind+" m("+cutMeaningColumns+"))", "id")
}

// cutWalkByOwner is rows, the representative windows of the meaning arm of kind
// (cutWalkRepresentativesOf), by each one's owner: cutWalkOwner of its window id, or its id where
// it has none, as an issue has. It fails the test on an owner with two.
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

// cutWalkRawCounts is how many windows of each meaning arm's kind, by arm, stand at each exact
// distance from the query's vector before any test: the windows every arm's walk in statement
// reads (searchAsOfWindows), of its kind, project (every project's where statement names none) and
// model, with an embedding, embedded at or before cut. One read, by one statement, serves every
// case of a fixture, since no case changes embeddings.
func cutWalkRawCounts(t *testing.T, database *store.Store, cut asof.Cut, statement explaintest.Statement) map[string]map[string]int {
	t.Helper()
	kinds := searchKindsAsked(searchMeaningUnindexedKinds)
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

// cutWalkEligible is how many windows of each distance pass the test of the arm of kind, which
// cutWalkRules reads only for a side whose list, of sides, is full, as long as limit. raw is the
// arm's counts before any test (cutWalkRawCounts), which no count of eligible windows exceeds.
// Where a full list keeps fewer windows than raw counts at a distance either side keeps, it reads
// main's walk of the arm with its limit removed (cutWalkUnlimited), every window whose test passes
// at every distance, and answers that walk's counts and its rows; unlimited, where it is not nil,
// is that walk as a caller already read it of the same main, and is answered without reading it
// again. Elsewhere every full list keeps at least raw's count of each such distance, so no run
// crosses the limit, and it answers raw.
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

// cutWalkUnlimited is main, the frozen oracle's statement, with the limit of the walk of the arm of
// kind removed (cutMainWindows): its $7 for the issue arm, searchWindowLimit for every other.
func cutWalkUnlimited(t *testing.T, main explaintest.Statement, kind string) explaintest.Statement {
	t.Helper()
	walk := cutWalkTest(kind)
	limit := searchWindowLimit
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

// cutPageSelect is where a search statement's final select begins (searchPageAndTailReading):
// the select over the finished page row, which adds the second headline and the text it is cut
// from to the page's own columns. Every member of the WITH list stands before it, so a helper
// that adds members or replaces the select cuts the text here.
const cutPageSelect = "\nselect p.total,"

// cutReading is statement with final in place of its final select, the page, which it keeps as a
// member of its WITH list that nothing reads, so that the member still types every parameter the
// page reads.
func cutReading(t *testing.T, statement explaintest.Statement, final string) explaintest.Statement {
	t.Helper()
	boundary := strings.Index(statement.SQL, cutPageSelect)
	if boundary < 0 {
		t.Fatal("the meaning statement has no final page select")
	}
	statement.SQL = statement.SQL[:boundary] + ", unused_page as (" + statement.SQL[boundary:] + ")\n" + final
	return statement
}

// cutReadStrings runs statement, whose rows are one text each, under the meaning scan's settings
// (runSearchStatement), and answers its rows in the order it gives them, an empty list for none.
func cutReadStrings(t *testing.T, database *store.Store, statement explaintest.Statement) []string {
	t.Helper()
	read := []string{}
	runSearchStatement(t, t.Context(), database, statement.SQL, statement.Args, searchScanSettings(searchMeaningScan, time.Minute),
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

// cutRelationSelect is the select that reads each row of relation, a relation of a meaning
// statement's WITH list or a select over one, as JSON, in the order order gives.
func cutRelationSelect(relation, order string) string {
	return "select to_jsonb(cut_row)::text from " + relation + " cut_row order by " + order
}

// cutSearchRoute is the route a routed page is served by, the key of asof.AbsentFields that its
// Dispatch-As-Of-Absent is held to.
const cutSearchRoute = "GET /api/v1/search/results"

// cutRoutedPage is one page of the routed search at a cut (cutRoutedPages): stage, which names it
// in a problem; head, the rows the route's own meaning statement answered, as the production
// scanner read them (cutScans), and main, main's rows at the page's positions with the routed
// arguments, read by the same scanner (cutReadResponse); and the Dispatch-As-Of-Absent the route
// answered, absent, and the one main's page gives, expectedAbsent.
type cutRoutedPage struct {
	stage                  string
	head, main             displaymodel.SearchResponse
	absent, expectedAbsent string
}

// cutRoutedStatementBound gives a large-corpus routed meaning statement at a cut 60 s and its
// keyword fallback the usual 6 s, through the server's cutStatementBound; such a server sets no
// searchCutKeywordBudget, since a routed page that falls back fails cutRoutedPageCheck at any
// budget. These tests check answers and reads, not speed, so the production 9 s meaning share
// must not decide a routed page under load. Routed reads get the same margin as direct comparison
// reads (cutReadResponse).
const cutRoutedStatementBound = 66 * time.Second

// cutRoutedPageCheck builds the check of one routed page's meaning answer at offset. A degraded
// answer ran no undegraded meaning statement; an empty first page contradicts this corpus's
// positive vectors. searchStatementSent fails on the check's answer, and cutControlDegradedPage
// requires the same check to find a routed meaning_timeout page.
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

// cutControlDegradedPage routes the first page of search through a server on the same corpus
// whose meaning statement has 100 ms. holdMeaningStatements prevents it from answering before
// that bound, however fast the machine is. The keyword fallback keeps pastTheRun of the server's
// bound (server.searchCutKeywordBudget), so a loaded machine cannot end it before it answers: the
// control checks the page the fallback answers, not how fast it reads. It finds the keyword hit
// that the unchanged one_ask_crosses_cap corpus supplies, the ask whose question holds the
// query's word (cutReadsCrossingFixture), so the route answers a real meaning_timeout page rather
// than a stand-in response. The control fails unless that response is degraded meaning_timeout
// and the routed sites' undegraded-page check (cutRoutedPageCheck) reports meaning_timeout for
// it, and logs what that check found.
func cutControlDegradedPage(t *testing.T, database *store.Store, embedder *fakeEmbedder, cut asof.Cut, search cutSearch, label string) {
	t.Helper()
	statements := &statementCounter{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: database, tracer: statements, embedder: embedder, cutStatementBound: pastTheRun + 100*time.Millisecond,
	})
	served.searchCutKeywordBudget = pastTheRun
	release := holdMeaningStatements(t, database)
	defer release()
	target := withAsOf(t, "/api/v1/search/results?"+search.query.Encode(), cut)
	var answer displaymodel.SearchResponse
	routed := searchStatementSent(t, statements, handler, target, cut.String(), "meaning statements",
		func(sql string) bool { return strings.Contains(sql, cutMeaningStatementMarker) },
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

// cutRoutedPages reads every page of the routed search of query at cut, at the default page size,
// from offset 0 until neither the routed statement nor main's has a reachable row left. Each page
// is one request through the route of routes, as alice, which must answer undegraded and, at offset
// 0, with a result at least, since the fixture's positive vectors give real hits above the
// unchanged similarity floor. Its own meaning statement is captured (searchStatementSent) and held
// to live at the page's offset (cutRoutedStatement), and each hit it returns is held visible to
// alice (cutHitsVisible). The rows that statement answered, as the production scanner read them
// before the route stamped and decorated them (cutScans), must give the routed answer's results,
// ranks and counts, so that a comparison of those rows compares the routed page. mainRows is every
// reachable row of main's statement in its page's order, read once with main's arguments and every
// reachable row on its page (cutEveryRow); main's arguments are live's, which cutRoutedStatement
// holds each routed page's to. Each page is held to mainRows at the page's positions (cutPageOf):
// the page's order is total (searchPageAndTailReading), so those rows are main's page at that
// offset, and each further run of main would read the same list. main's page gives the
// Dispatch-As-Of-Absent the routed page must carry (cutExpectedAbsent).
func cutRoutedPages(t *testing.T, database *store.Store, routes cutServer, cut asof.Cut, live explaintest.Statement, mainRows displaymodel.SearchResponse, query url.Values, label string) []cutRoutedPage {
	t.Helper()
	capture := &cutCapture{handler: routes.handler}
	var pages []cutRoutedPage
	for offset := 0; ; offset += searchDefaultLimit {
		paged := maps.Clone(query)
		if offset > 0 {
			paged.Set("offset", strconv.Itoa(offset))
		}
		page := cutRoutedPage{stage: fmt.Sprintf("routed page at offset %d", offset)}
		capture.last = nil
		routes.scans.reset()
		routed := searchStatementSent(t, routes.statements, capture, withAsOf(t, "/api/v1/search/results?"+paged.Encode(), cut), cut.String(), "meaning statements",
			func(sql string) bool { return strings.Contains(sql, cutMeaningStatementMarker) },
			cutRoutedPageCheck(offset))
		if capture.last == nil {
			t.Fatalf("%s %s: the routed answer was not recorded", label, page.stage)
		}
		cutRoutedStatement(t, routed, live, offset, label+" "+page.stage)
		answered := decodeBody[displaymodel.SearchResponse](t, capture.last)
		cutHitsVisible(t, database, answered.Results, routed.Args[searchMeaningSeenParam-1], label+" "+page.stage)
		page.head = routes.scans.one(t, label+" "+page.stage)
		page.main = cutPageOf(mainRows, offset)
		page.absent = capture.last.Header().Get(contracts.DispatchAsOfAbsentHeader)
		page.expectedAbsent = cutExpectedAbsent(t, routes.served, cut, page.main)
		if !slices.Equal(cutIdentities(answered), cutIdentities(page.head)) || answered.Total != page.head.Total || answered.Reachable != page.head.Reachable {
			t.Errorf("%s %s: the rows the routed statement answered give %q, total %d, reachable %d, not the routed answer's %q, total %d, reachable %d",
				label, page.stage, cutIdentities(page.head), page.head.Total, page.head.Reachable, cutIdentities(answered), answered.Total, answered.Reachable)
		}
		pages = append(pages, page)
		if offset+searchDefaultLimit >= max(page.head.Reachable, page.main.Reachable) {
			return pages
		}
	}
}

// cutEveryRow is statement, a meaning statement at a cut, with its page's limit ($3) past every
// row it can reach and its offset ($6) at 0, so that one run gives every reachable row in the
// page's order.
func cutEveryRow(statement explaintest.Statement) explaintest.Statement {
	statement.Args = slices.Clone(statement.Args)
	statement.Args[cutArgLimit], statement.Args[cutArgOffset] = math.MaxInt32, 0
	return statement
}

// cutPageOf is the page at offset of rows, every reachable row of a statement in its page's order
// (cutEveryRow): rows' results at the page's positions, at most searchDefaultLimit of them, with
// rows' counts.
func cutPageOf(rows displaymodel.SearchResponse, offset int) displaymodel.SearchResponse {
	from, to := min(offset, len(rows.Results)), min(offset+searchDefaultLimit, len(rows.Results))
	rows.Results, rows.Offset = rows.Results[from:to:to], offset
	return rows
}

// cutCapture serves each request through handler and keeps the recorder of the last one, so that
// the headers of the request searchStatementSent sends can be read.
type cutCapture struct {
	handler http.Handler
	last    *httptest.ResponseRecorder
}

func (c *cutCapture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.handler.ServeHTTP(w, r)
	c.last, _ = w.(*httptest.ResponseRecorder)
}

// cutRoutedStatement holds routed, the meaning statement a routed page sent, to live at that page's
// offset: live's SQL, and live's arguments with the page's offset.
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
		if !reflect.DeepEqual(routed.Args[at], expected[at]) {
			t.Errorf("%s: the route sent $%d as %#v, the head's statement takes %#v", label, at+1, routed.Args[at], expected[at])
		}
	}
}

// cutExpectedAbsent is the Dispatch-As-Of-Absent the production writer gives page, a page of raw
// scanned results at cut: what served.searchAsksAtTheCut leaves out of the page's ask
// hits (searchAskBlocksMovedStatement and asof.AsksWordingUnknownStatement, sent through the store
// bound to cut as a routed request's context binds them), named by pastAnswer.WriteHeader
// (asof.WriteHeaders). dispatchRequest sends no Dispatch-Trees header, so the routed page reads no
// display trees.
func cutExpectedAbsent(t *testing.T, served *server, cut asof.Cut, page displaymodel.SearchResponse) string {
	t.Helper()
	answer := &pastAnswer{ResponseWriter: httptest.NewRecorder(), route: cutSearchRoute, cut: cut, misnamed: misnamedAbsent}
	ctx := context.WithValue(asof.WithCut(t.Context(), cut), pastAnswerKey{}, answer)
	if len(page.Results) > 0 {
		if err := served.searchAsksAtTheCut(ctx, page.Results, false); err != nil {
			t.Fatalf("searchAsksAtTheCut over main's page: %v", err)
		}
	}
	answer.WriteHeader(http.StatusOK)
	return answer.Header().Get(contracts.DispatchAsOfAbsentHeader)
}

// cutReadResponse runs statement under the meaning scan's settings and reads its rows through the
// production scanner. offset is the page's offset, which the scanner records and does not apply.
func cutReadResponse(t *testing.T, database *store.Store, statement explaintest.Statement, offset int) displaymodel.SearchResponse {
	t.Helper()
	return cutScanResponse(t, database, statement, offset, nil)
}

// cutScanResponse is cutReadResponse, with the statement's rows handed to the scanner through
// trailing where it is not nil, which keeps their last column from the scanner.
func cutScanResponse(t *testing.T, database *store.Store, statement explaintest.Statement, offset int, trailing *cutTrailingRows) displaymodel.SearchResponse {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, setting := range searchScanSettings(searchMeaningScan, time.Minute) {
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
	// scanSearchRows reads every row; its limit is recorded in the answer and truncates nothing.
	response, err := scanSearchRows(scanned, searchAtCutQuery, searchDefaultLimit, offset, false)
	if err != nil {
		t.Fatalf("scan the meaning statement's rows: %v", err)
	}
	return response
}

// cutTrailingRows hands a reader Rows, a statement's rows, without their last column: each Scan
// scans that column as well and keeps each of its values that is not null in kept, in the order
// the rows come. scanSearchRows reads rows through Next, Scan and Err alone.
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

// cutResponseRows is response as rule 5 holds it (cutStageProblems): each result whole, at its
// position, as JSON that holds every field scanSearchRows fills and the rank's exact float64 bits,
// then a last row of its total and reachable counts.
func cutResponseRows(t *testing.T, response displaymodel.SearchResponse) []string {
	t.Helper()
	rows := make([]string, 0, len(response.Results)+1)
	for at, result := range response.Results {
		rows = append(rows, asJSON(t, map[string]any{
			"position": at + 1, "rank_bits": fmt.Sprintf("%016x", math.Float64bits(result.Rank)), "result": result,
		}))
	}
	return append(rows, fmt.Sprintf("total %d, reachable %d", response.Total, response.Reachable))
}

// cutIdentities is each result's kind, id and exact rank bits, at the result's position.
func cutIdentities(response displaymodel.SearchResponse) []string {
	identities := make([]string, len(response.Results))
	for at, result := range response.Results {
		identities[at] = fmt.Sprintf("%s:%s:%016x", result.Kind, result.ID, math.Float64bits(result.Rank))
	}
	return identities
}

// cutHitsVisible fails the test on each of results that actor, a visibility argument
// (refs.VisibilityArg), may not see.
func cutHitsVisible(t *testing.T, database *store.Store, results []displaymodel.SearchResult, actor any, label string) {
	t.Helper()
	for _, result := range results {
		kind, address := result.Kind, "$1"
		if kind == "document" {
			kind, address = "artifact", "(select ref_key from public.artifacts where id = $1::uuid)"
		}
		var visible bool
		if err := database.Pool.QueryRow(t.Context(), "select "+refs.VisibleKind(kind, address, "$2"), result.ID, actor).Scan(&visible); err != nil {
			t.Fatalf("read whether %s %s is visible: %v", result.Kind, result.ID, err)
		}
		if !visible {
			t.Errorf("%s: returned the hidden %s %s", label, result.Kind, result.ID)
		}
	}
}

// cutUnpaged is statement with its page over every row of the ranked list, legs_unique joined to
// fused, instead of the page its offset and size cut, so that it reads the full reachable
// sequence.
func cutUnpaged(t *testing.T, statement explaintest.Statement) explaintest.Statement {
	t.Helper()
	boundary := strings.Index(statement.SQL, cutPageSelect)
	if boundary < 0 || strings.Count(statement.SQL[boundary:], "(page r left join") != 1 {
		t.Fatal("the meaning statement's page and tail no longer have the shape cutUnpaged reads")
	}
	shown := strings.Replace(searchAsOfShown, "\npage as (", "\nunpaged_page as (", 1)
	shown = strings.ReplaceAll(shown, searchAsOfRankedPage, "unpaged_ranked")
	statement.SQL = statement.SQL[:boundary] + `,
unpaged_ranked as (
  select l.*, f.score, f.own_lead
    from legs_unique l join fused f using (kind, id)
)` + shown + strings.Replace(statement.SQL[boundary:], "(page r left join", "(unpaged_page r left join", 1)
	return statement
}

// cutReadsCrossingFixture adds the scenario one_ask_crosses_cap to newCutReadsCorpus's fixture: an
// ask of project's first issue, whose question holds the query's word, with
// searchWindowCandidates+3 windows at one vector (crowdOneItemsWindows), their covers alternating
// between two blocks so that the run's windows differ, as rule 3 needs. The vector is nearer the
// query's than every window of the corpus (0.3 to 0.95, loadCutReadsWindows) and farther than the
// ask of no issue's (0.98, cutReadsDocumentAsk) and the tie group's (0.99, newCutReadsCorpus), so
// the ask arm's list keeps both and fills behind them with windows of that one ask, and its run
// crosses the window limit with one owner, rule 3's case (cutWalkRules). The ask arm is the one
// arm a search at a cut walks windows of many owners in whose list one owner can cross the limit:
// an issue has one window, and the moved posts' arm reads copies, not embeddings. It answers the
// new cut, the database's now, once the keyword table's fill has reached it (cutReadsCutNow).
func cutReadsCrossingFixture(t *testing.T, database *store.Store, handler http.Handler, embedder *fakeEmbedder, project string) asof.Cut {
	t.Helper()
	ctx := t.Context()
	var issue string
	if err := database.Pool.QueryRow(ctx, `select key from public.issues where project_key = $1 order by key limit 1`, project).Scan(&issue); err != nil {
		t.Fatalf("read the first issue of %s: %v", project, err)
	}
	ask := createSearchAsk(t, handler, issue, "Which wibbleflorp passage do the soundings chart?")
	blocks := [...]string{"b1", "b2"}
	crowdOneItemsWindows(t, database, embedder, "ask", refs.ItemAsk.WindowOwnerKey(ask), project,
		searchWindowCandidates+3, angledVector(0.979, 2))
	if _, err := database.Pool.Exec(ctx, `update public.embeddings
		set covers = array[case when substring(id from '#c([0-9]+)$')::int % 2 = 0 then $2::text else $3::text end]
		where kind = 'ask_part' and id like $1`, "ask/"+ask+"#c%", blocks[0], blocks[1]); err != nil {
		t.Fatalf("cover the windows of ask %s with two blocks: %v", ask, err)
	}
	cut := cutReadsCutNow(t, database)
	t.Logf("one_ask_crosses_cap: ask %s holds %d windows at a cosine of 0.979, against the window limit of %d, covering %q; the cut is %s",
		ask, searchWindowCandidates+3, searchWindowCandidates, blocks, cut)
	return cut
}

// cutReadsDocumentAsk adds to newCutReadsCorpus's fixture, in project, an ask of no issue:
// alice's ask on a document of project (createProjectDocument), with one window of kind ask_part
// at a cosine of 0.98 with the query's vector, nearer than every window of the corpus (0.3 to
// 0.95, loadCutReadsWindows) and farther than the tie group's (0.99, newCutReadsCorpus), so that
// the ask arm's walk keeps it while the tie group stays the least distance of its list
// (cutControlTies). Its project is its document's, which the ask arm's item map reads through
// searchAsOfAskDocumentProject, since it has no issue to read it from. It waits for the server's
// detached work on the two writes (awaitBackgroundWrites, safeHorizon) and answers the ask's id;
// the caller takes its cut after it.
func cutReadsDocumentAsk(t *testing.T, database *store.Store, handler http.Handler, served *server, embedder *fakeEmbedder, project string) string {
	t.Helper()
	document := createProjectDocument(t, handler, project, "Reef notes", "# Reef notes\n\nThe passages of the reef.\n")
	asked := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks",
		map[string]any{"question": "Which passage do the notes chart?"}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask on the document %s of %s: status=%d body=%s", document.ID, project, asked.Code, asked.Body.String())
	}
	ask := decodeBody[model.Ask](t, asked).ID
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
		values ('ask_part', $1, 'the window of an ask of no issue', md5($1), md5($1), $2, $3::vector, now(), array['b1'], $4)`,
		refs.ItemAsk.WindowOwnerKey(ask)+"#c1", embedder.Identity(), embed.Literal(angledVector(0.98, 2)), project); err != nil {
		t.Fatalf("write the window of the ask %s on the document %s: %v", ask, document.ID, err)
	}
	return ask
}

// cutSides names the two sides of an arm's walk as a problem names them, the head's first.
var cutSides = [...]string{"the head's", "main's"}

// cutSidesKeep answers, for each side of an arm's walk in cutSides' order, whether its rows
// (cutWalkWindows), head's or main's, hold a window of owner (cutWalkOwner).
func cutSidesKeep(head, main []string, owner string) [len(cutSides)]bool {
	var kept [len(cutSides)]bool
	for at, rows := range [...][]string{head, main} {
		kept[at] = slices.ContainsFunc(rows, func(row string) bool { return cutWalkOwner(row) == owner })
	}
	return kept
}

// cutKeepsDocumentAsk fails the test unless the ask arm's walk keeps a window of ask, the ask of no
// issue cutReadsDocumentAsk wrote, on the head's side and on main's (arm, cutWalkArmOf): a search
// of one project whose ask map took an ask's project from its issue alone would drop it on the
// head's side, and a fixture whose walk no longer reaches it would test nothing.
func cutKeepsDocumentAsk(t *testing.T, arm cutWalkArm, ask, label string) {
	t.Helper()
	for at, kept := range cutSidesKeep(arm.head.rows, arm.main.rows, refs.ItemAsk.WindowOwnerKey(ask)) {
		if !kept {
			t.Errorf("%s: the ask arm's walk on %s side keeps no window of the ask %s, which has no issue and is on a document of the project searched",
				label, cutSides[at], ask)
		}
	}
}

// cutEventlessIssue is what cutReadsEventlessIssue wrote: issue, the key of the issue row with no
// whole-issue event in the project searched; message, the id of the moved post on it; the ids of its
// three asks: noBlock, with no block, blockHere, whose block is in a document of the project
// searched, and blockElsewhere, whose block is in a document of another project; otherIssue, the
// key of an issue row with no whole-issue event in that other project; and otherAsk, the id of its
// one ask, whose block is in a document of the project searched.
type cutEventlessIssue struct {
	issue, message, noBlock, blockHere, blockElsewhere, otherIssue, otherAsk string
}

// cutReadsEventlessIssue adds to newCutReadsCorpus's fixture, in project, an issue row with no
// whole-issue event, inserted into public.issues as cmd/dispatch-seed's writeIssues writes its
// rows (write_core.go): created now, before the cut the caller takes after it, and updated a day
// later, after that cut, so that the issues shadow holds no issue at the cut and
// asof.IssueUnchangedAfter does not hold of the row. On it alice writes three asks through their
// routes, so that the keyword table holds each ask's version at the cut and the asks shadow holds
// each ask there, and a message as the base writes one (baseIssueMessage), which release 1 carries
// to a moved post; each appends an event of its own, which names the issue as its owner and is no
// whole-issue event. Of the asks, one has no block, one's block is in a
// document of project (createProjectDocument), and one's is in a document of another project,
// inserted into public.artifacts as cmd/dispatch-seed's writeDocument writes one (write_docs.go).
// It adds a second such issue row in that other project, with one ask whose block is in the
// document of project: the shape the seed's planAsks gives a block ask, as the third ask's is, and
// no route gives one, which only a statement whose walk reads every project's windows reads
// (cutBeforeFillKeepsOtherProjectAsk). Each block is written onto its ask's row as
// cmd/dispatch-seed's writeAsks writes one (write_items.go). Both documents are written before the
// cut, since main's test reads a document's project at the cut.
//
// Each ask has one window, at a cosine of its own with the query's vector: nearer than every
// window of the corpus (0.3 to 0.95, loadCutReadsWindows) and farther than the tie group's (0.99,
// newCutReadsCorpus) and the ask of no issue's (0.98, cutReadsDocumentAsk), so that each walk
// reaches it and no run of more than one owner stands at a limit. The windows are inserted with no
// project, and embeddings_project_key_label (migration 20261110064913) gives each its owner's,
// which for each of them is its issue's project: the test fails otherwise, since a search of one
// project walks that project's windows alone. The moved post's windows are embedded nearer still
// (0.985) and copied under the project searched (embedMovedPostAs), so the moved posts' arm reaches
// it. It fails, too, where a whole-issue event of either issue exists once the writes are done:
// each row must stay one with no whole-issue event. It waits for the server's detached work on the
// writes (awaitBackgroundWrites, safeHorizon) before it writes the windows.
func cutReadsEventlessIssue(t *testing.T, database *store.Store, handler http.Handler, served *server, embedder *fakeEmbedder, project string) cutEventlessIssue {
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
	here := createProjectDocument(t, handler, project, "Shoal notes", "# Shoal notes\n\nThe soundings of the shoal.\n").ID
	var elsewhere string
	if err := database.Pool.QueryRow(ctx, `
		insert into public.artifacts (project_key, slug, name, kind, is_primary, created_by)
		values ($1, 'lagoon-notes', 'Lagoon notes', 'doc', false, '{"kind":"user","id":"alice"}'::jsonb)
		returning id::text`, other).Scan(&elsewhere); err != nil {
		t.Fatalf("insert a document of %s: %v", other, err)
	}
	row.message = baseIssueMessage(t, database, row.issue, "alice", "The soundings of the shoal came back.")
	ask := func(issue, question string) string {
		asked := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": question}, "alice")
		if asked.Code != http.StatusCreated {
			t.Fatalf("ask on the issue %s: status=%d body=%s", issue, asked.Code, asked.Body.String())
		}
		return decodeBody[model.Ask](t, asked).ID
	}
	row.noBlock = ask(row.issue, "Which sounding do we trust?")
	row.blockHere = ask(row.issue, "Which chart holds the shoal?")
	row.blockElsewhere = ask(row.issue, "Which chart holds the lagoon?")
	row.otherAsk = ask(row.otherIssue, "Which chart holds the reef?")
	for _, block := range []struct{ ask, id, document string }{
		{row.blockHere, "shoal-chart", here}, {row.blockElsewhere, "lagoon-chart", elsewhere}, {row.otherAsk, "reef-chart", here},
	} {
		if _, err := database.Pool.Exec(ctx, `update public.asks set block_id = $2, block_artifact_id = $3::uuid where id = $1::uuid`,
			block.ask, block.id, block.document); err != nil {
			t.Fatalf("put the block of the ask %s in the document %s: %v", block.ask, block.document, err)
		}
	}
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	for _, window := range []struct {
		kind, owner, project string
		cosine               float64
	}{
		{"ask_part", refs.ItemAsk.WindowOwnerKey(row.noBlock), project, 0.975},
		{"ask_part", refs.ItemAsk.WindowOwnerKey(row.blockHere), project, 0.97},
		{"ask_part", refs.ItemAsk.WindowOwnerKey(row.blockElsewhere), project, 0.965},
		{"ask_part", refs.ItemAsk.WindowOwnerKey(row.otherAsk), other, 0.96},
	} {
		cutWriteLabelledWindow(t, database, embedder, window.kind, window.owner, "a window of a post on an issue with no whole-issue event",
			window.cosine, window.project, window.owner)
	}
	embedMovedPostAs(t, database, row.message, embedder.Identity(), project, angledVector(0.985, 2))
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

// cutWriteLabelledWindow writes one window of kind of the item whose window owner key owner names,
// with snapshot as its text, at a cosine of cosine with the query's vector, embedded now under
// embedder's identity and inserted with no project, and fails the test unless
// embeddings_project_key_label (migration 20261110064913) gives it project, its issue's; what
// names the item in the failure.
func cutWriteLabelledWindow(t *testing.T, database *store.Store, embedder *fakeEmbedder, kind, owner, snapshot string, cosine float64, project, what string) {
	t.Helper()
	var labelled string
	if err := database.Pool.QueryRow(t.Context(), `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		values ($1, $2, $3, md5($2), md5($2), $4, $5::vector, now(), array['b1'])
		returning coalesce(project_key, '')`,
		kind, owner+"#c1", snapshot, embedder.Identity(), embed.Literal(angledVector(cosine, 2))).Scan(&labelled); err != nil {
		t.Fatalf("write the window of %s: %v", what, err)
	}
	if labelled != project {
		t.Fatalf("the window of %s took the project %q from embeddings_project_key_label, want %s, its issue's", what, labelled, project)
	}
}

// cutKeepsEventlessIssuePosts fails the test unless each side of search, the search of one project
// (arms, cutSearchHolds), keeps of the posts on cutReadsEventlessIssue's issues, neither of which
// exists at the cut, what main's test keeps (cutMainMeaningBody): no row of the moved post in the
// moved posts' arm on the head's side (searchAsOfMovedCommentArm's test asof.IssueAtCut) nor in
// main's message arm, whose inner join of the issue at the cut drops it (cutMovedArmIDs); none of
// the ask with no block, whose project main's coalesce(i.project_key, p.key) reads as null, with
// no issue at the cut and no document; a window of the ask whose block is in a document of the
// project searched, whose project that coalesce reads from the document; none of the ask whose
// block is in another project's document; and none of the other project's issue's ask, whose
// window is of that other project, so that neither side's walk reads it, though its block is in a
// document of the project searched. A fixture whose walks no longer reach these posts, or whose
// issues exist at the cut, would test nothing of them: cutControlEventlessIssue shows the moved
// posts' arm reaches the moved post once its test of the issue is taken out.
func cutKeepsEventlessIssuePosts(t *testing.T, database *store.Store, search cutSearch, arms map[string]cutWalkArm, row cutEventlessIssue, label string) {
	t.Helper()
	for at, ids := range cutMovedArmIDs(t, database, search.live, search.main) {
		if slices.Contains(ids, row.message) {
			t.Errorf("%s: the moved posts' arm on %s side keeps the moved post %s on the issue %s, which does not exist at the cut",
				label, cutSides[at], row.message, row.issue)
		}
	}
	for _, post := range []struct {
		owner, what, issue string
		kept               bool
	}{
		{refs.ItemAsk.WindowOwnerKey(row.noBlock), "the ask with no block", row.issue, false},
		{refs.ItemAsk.WindowOwnerKey(row.blockHere), "the ask whose block is in a document of the project searched", row.issue, true},
		{refs.ItemAsk.WindowOwnerKey(row.blockElsewhere), "the ask whose block is in a document of another project", row.issue, false},
		{refs.ItemAsk.WindowOwnerKey(row.otherAsk), "the ask of another project's issue whose block is in a document of the project searched", row.otherIssue, false},
	} {
		arm := arms["ask"]
		for at, kept := range cutSidesKeep(arm.head.rows, arm.main.rows, post.owner) {
			if kept != post.kept {
				t.Errorf("%s: the ask arm's walk on %s side keeps a window of %s on the issue %s, which does not exist at the cut: %t, want %t",
					label, cutSides[at], post.what, post.issue, kept, post.kept)
			}
		}
	}
}

// cutMovedArmIDs is, for each side in cutSides' order, the ids of the posts the moved posts' arm
// answers: meaning_moved_comment of head, the head's statement (searchAsOfMovedCommentArm), and
// meaning_moved_message of main, main's (cutMainMovedMessage), each read from a run of its own
// statement.
func cutMovedArmIDs(t *testing.T, database *store.Store, head, main explaintest.Statement) [len(cutSides)][]string {
	t.Helper()
	return [len(cutSides)][]string{
		cutReadStrings(t, database, cutReading(t, head, "select id from meaning_moved_comment")),
		cutReadStrings(t, database, cutReading(t, main, "select id from meaning_moved_message")),
	}
}

// cutBeforeFillKeepsOtherProjectAsk holds the ask arm of search, a search of the project searched
// before the fill (cutSearchAt, filled false), to main's by rules 1 to 4 (cutWalkRules) and by
// rule 5 on its representative windows (cutStageProblems), and fails the test unless each side's
// walk keeps a window of row.otherAsk (cutSidesKeep), label naming the case: that ask, of an
// issue of another project that does not exist at the cut, with its block in a document of the
// project searched, main's test keeps, its coalesce(i.project_key, p.key) reading the document's
// project with i null. The routed search takes the statement of one project once the fill is
// done, so cutSearchHolds cannot hold this statement, and this check reads the one arm it changes.
// It answers that arm, whose main side cutControlBeforeFill holds its copy to.
func cutBeforeFillKeepsOtherProjectAsk(t *testing.T, database *store.Store, search cutSearch, row cutEventlessIssue, label string) cutWalkArm {
	t.Helper()
	arm := cutWalkArmOf(t, database, search.raw["ask"], search.live, search.main, "ask")
	for _, problem := range cutArmProblems(label+" before the fill, representative windows of the ask arm", arm) {
		t.Errorf("%s before the fill: %s", label, problem.text)
	}
	for at, kept := range cutSidesKeep(arm.head.rows, arm.main.rows, refs.ItemAsk.WindowOwnerKey(row.otherAsk)) {
		if !kept {
			t.Errorf("%s before the fill: the ask arm's walk on %s side keeps no window of the ask %s of the issue %s of another project, which does not exist at the cut, whose block is in a document of the project searched",
				label, cutSides[at], row.otherAsk, row.otherIssue)
		}
	}
	return arm
}

// cutControlBeforeFill plants, on a copy of search's head statement (cutSearchAt, filled false), an
// ask map whose project test reads the project of the ask's issue alone, else its document's, and
// so keeps no ask by its block's document: searchAsOfAsksOfEveryProject replaced, by its text, by
// the test that coalesce(searchAsOfIssueProject, searchAsOfAskDocumentProject) is the project
// searched (searchOneProject). That map drops row.otherAsk, and the control fails the test unless
// the head's side then keeps no window of it (cutSidesKeep) where main's side of arm, the ask arm
// cutBeforeFillKeepsOtherProjectAsk read of search, keeps one, label naming the case.
func cutControlBeforeFill(t *testing.T, database *store.Store, search cutSearch, arm cutWalkArm, row cutEventlessIssue, label string) {
	t.Helper()
	if count := strings.Count(search.live.SQL, searchAsOfAsksOfEveryProject); count != 1 {
		t.Fatalf("%s: the head's statement before the fill holds %d of the ask map's project test, want 1: the control has nothing to plant on", label, count)
	}
	planted := search.live
	planted.SQL = strings.Replace(planted.SQL, searchAsOfAsksOfEveryProject,
		searchOneProject.of("coalesce("+searchAsOfIssueProject("k.issue_key")+", "+searchAsOfAskDocumentProject+")"), 1)
	kept := cutSidesKeep(cutWalkWindows(t, database, planted, "ask"), arm.main.rows, refs.ItemAsk.WindowOwnerKey(row.otherAsk))
	if kept[0] {
		t.Errorf("%s: the control made the ask map before the fill test the project of the ask's issue alone, and the check found no window of the ask %s missing on the head's side (main's side keeps it: %t)",
			label, row.otherAsk, kept[1])
		return
	}
	t.Logf("%s: the control made the ask map before the fill test the project of the ask's issue alone, and the check found the ask %s missing on the head's side", label, row.otherAsk)
}

// cutControlEventlessIssue plants, on a copy of search's head statement (search.live, the search
// of one project at cut), the ask arm's test that a post's issue exists at the cut
// (searchAsOfEntryIssueAtCut, in its searchAsOfPostWindows) replaced by true, by its text, as
// cutReadsMapControl plants its copy. The copy takes the present issue's project for
// cutReadsEventlessIssue's ask with no block and its ask whose block is in another project's
// document, which main drops. It fails the test unless the rules (cutWalkRules) or rule 5 on the
// arm's representative windows (cutStageProblems) find a problem on the copy, label naming the
// case. On a second copy it replaces the moved posts' arm's test of the issue at the cut
// (asof.IssueAtCut in searchAsOfMovedCommentTest, once in the walk of the projects read through
// their indexes and once in the exact read) by true, and fails the test unless that arm then keeps
// row's moved post (cutMovedArmIDs), so cutKeepsEventlessIssuePosts' finding no row of it comes
// from that test and not from a walk that never reached the post.
func cutControlEventlessIssue(t *testing.T, database *store.Store, search cutSearch, arms map[string]cutWalkArm, row cutEventlessIssue, cut asof.Cut, label string) {
	t.Helper()
	test := searchAsOfEntryIssueAtCut(cut.Literal())
	if count := strings.Count(search.live.SQL, test); count != 1 {
		t.Fatalf("%s: the head's statement holds %d of the post windows' test that the issue exists at the cut, want 1, in the ask arm: the control has nothing to plant on",
			label, count)
	}
	planted := search.live
	planted.SQL = strings.Replace(planted.SQL, test, "true", 1)
	cutControlPostArms(t, database, search, arms, planted, label, func(kind string) string {
		return "made the " + kind + " arm's test that a post's issue exists at the cut true"
	})
	moved := asof.IssueAtCut("c.issue_key", cut.Literal())
	if count := strings.Count(search.live.SQL, moved); count != 2 {
		t.Fatalf("%s: the head's statement holds %d of the moved posts' arm's test that the issue exists at the cut, want 2, one in each of its two walks: the control has nothing to plant on",
			label, count)
	}
	planted = search.live
	planted.SQL = strings.ReplaceAll(planted.SQL, moved, "true")
	if ids := cutMovedArmIDs(t, database, planted, search.main)[0]; !slices.Contains(ids, row.message) {
		t.Errorf("%s: the control made the moved posts' arm's test that a post's issue exists at the cut true, and the arm keeps no row of the moved post %s on the issue %s: %q",
			label, row.message, row.issue, ids)
		return
	}
	t.Logf("%s: the control made the moved posts' arm's test that a post's issue exists at the cut true, and the arm keeps the moved post %s", label, row.message)
}

// cutControlPostFilters plants, on a copy of search's head statement (search.live, a search of one
// project at cut narrowed by a status or by an updated_since, cutReadsFilters), both of
// searchAsOfPostFilters' filters taken out of the held of the ask arm, by their text, as
// cutControlEventlessIssue plants its copy; searchAsOfPostWindows says what those filters test. It
// fails the test unless the rules (cutWalkRules) or rule 5 on the arm's representative windows
// (cutStageProblems) find a problem on the copy, held to main's side of arms, the arms
// cutSearchHolds read of search, label naming the case.
func cutControlPostFilters(t *testing.T, database *store.Store, search cutSearch, arms map[string]cutWalkArm, cut asof.Cut, label string) {
	t.Helper()
	filters := searchAsOfPostFilters("asks", cut.Literal())
	if count := strings.Count(search.live.SQL, filters); count != 1 {
		t.Fatalf("%s: the head's statement holds %d of the status and updated_since filters of the ask arm's held, want 1: the control has nothing to plant on",
			label, count)
	}
	planted := search.live
	planted.SQL = strings.Replace(planted.SQL, filters, "", 1)
	cutControlPostArms(t, database, search, arms, planted, label, func(kind string) string {
		return "took the status and updated_since filters out of the " + kind + " arm's held"
	})
}

// cutControlPostArms holds the ask arm of planted, a copy of search's head statement on which a
// control planted a fault, to main's side of arms, the arms cutSearchHolds read of search
// (cutArmProblems), and fails the test unless the arm gives a problem, label naming the case. did
// is what the control did to the arm, as the failure and the log name it.
func cutControlPostArms(t *testing.T, database *store.Store, search cutSearch, arms map[string]cutWalkArm, planted explaintest.Statement, label string, did func(kind string) string) {
	t.Helper()
	const kind = "ask"
	held := arms[kind]
	head := cutWalkSides(t, database, planted, []string{kind})[kind]
	arm := cutWalkArmOfSides(t, database, search.raw[kind], search.main, kind, head, held.main, held.unlimited)
	problems := cutArmProblems(label+" representative windows of the "+kind+" arm", arm)
	if len(problems) == 0 {
		t.Errorf("%s: the control %s, and neither the rules nor rule 5 found a problem", label, did(kind))
		return
	}
	t.Logf("%s: the control %s, and the checker found it: %s", label, did(kind), problems[0].text)
}

// cutArmProblems is the problems of arm by rules 1 to 4 (cutWalkRules) and by rule 5 on its
// representative windows (cutStageProblems), the stage stage names.
func cutArmProblems(stage string, arm cutWalkArm) []cutRuleProblem {
	return slices.Concat(cutWalkRules(arm.kind, arm.limit, arm.head, arm.main),
		cutStageProblems(stage, arm.head.representativeRows(), arm.main.representativeRows()))
}

// cutReadsCutNow answers a cut at the database's now, once the keyword table's fill has reached
// it, with every table vacuumed and analyzed after the fixture's writes.
func cutReadsCutNow(t *testing.T, database *store.Store) asof.Cut {
	t.Helper()
	ctx := t.Context()
	var now time.Time
	if err := database.Pool.QueryRow(ctx, "select clock_timestamp()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	cut := asof.CutAt(now)
	fillTextVersionsPast(t, database, cut)
	if _, err := database.Pool.Exec(ctx, "vacuum analyze"); err != nil {
		t.Fatal(err)
	}
	return cut
}

// cutReadsCostProblems holds the reads of each meaning arm under head, the head's statement of a
// search at a cut, to the same arm's reads under main, main's statement of the same search at the
// same cut, each measured in the same run (cutReadsArmBlocks), by rule 6 of the walk's acceptance
// (cutWalkRules): no arm reads more blocks under the head's statement than under main's. It
// answers, by the arm's kind, the text of a problem of rule 6 for each arm that reads more and for
// each arm that either side measured no blocks of, each naming the arm and both numbers, and none
// for an arm that holds. It logs each arm both sides measured, label naming the case, and, where
// the head's arm reads more, that arm by scan under each side's statement, so a failure shows both.
func cutReadsCostProblems(t *testing.T, head, main map[string]cutReadsArm, label string) map[string]string {
	t.Helper()
	problems := make(map[string]string)
	for _, kind := range searchKindsAsked(searchMeaningUnindexedKinds) {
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

// A version read before the row filters can pass rule 6 when main also reads a version for every
// window. The status filter splits the issue arm's windows, so requiring
// 0 < versionReads < checked independently detects that order. cutControlReadsVersion plants it.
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

// cutReadsVersionHolds fails the test on the problem cutReadsVersionProblem finds in the kind
// arm under head, the head's reads of a search at its cut, label naming the case.
func cutReadsVersionHolds(t *testing.T, head map[string]cutReadsArm, kind, label string) {
	t.Helper()
	if problem := cutReadsVersionProblem(t, head, kind, label); problem != "" {
		t.Errorf("%s: %s", label, problem)
	}
}

// cutReadsHold reads each meaning arm of live and of main, the head's and main's statement of
// one search at one cut (cutReadsArmBlocks), fails the test on each problem rule 6 finds between
// them (cutReadsCostProblems), label naming the case, and answers the head's and main's reads:
// the version-read check and the control of the read count read the head's (cutReadsVersionHolds,
// cutControlReadsDoubledCheck), and the controls of rule 6 read against main's.
func cutReadsHold(t *testing.T, database *store.Store, live, main explaintest.Statement, label string) (headReads, mainReads map[string]cutReadsArm) {
	t.Helper()
	mainReads = cutReadsArmBlocks(t, database, main)
	headReads = cutReadsArmBlocks(t, database, live)
	problems := cutReadsCostProblems(t, headReads, mainReads, label)
	for _, kind := range searchKindsAsked(searchMeaningUnindexedKinds) {
		if problem, found := problems[kind]; found {
			t.Errorf("%s: %s", label, problem)
		}
	}
	return headReads, mainReads
}

// cutControlReadsMainAsHead is the control of rule 6's checker (cutReadsCostProblems) on two sides
// that run one statement: main, main's statement of a search at a cut, read again
// (cutReadsArmBlocks) as the head's side, against mainReads, the reads of main the case read as
// main's side. It fails the test, naming the arm and both numbers, unless the checker finds no
// problem and each meaning arm reads the same blocks on both sides, a ratio of exactly 1
// (cutReadsUnequalArms): a checker that finds a problem where both sides run one statement, or a
// count that moves from one run of a statement to the next, would judge noise. label names the
// case. It then plants a read of one more block in each arm of a copy of main and requires that
// comparison to find every arm of the copy (cutControlReadsPlantedRead), so that equality does not
// come from a comparison that lets a few blocks pass.
func cutControlReadsMainAsHead(t *testing.T, database *store.Store, main explaintest.Statement, mainReads map[string]cutReadsArm, label string) {
	t.Helper()
	label += " control of rule 6 with main's statement as the head's"
	again := cutReadsArmBlocks(t, database, main)
	problems := cutReadsCostProblems(t, again, mainReads, label)
	unequal := cutReadsUnequalArms(again, mainReads)
	for _, kind := range searchKindsAsked(searchMeaningUnindexedKinds) {
		if problem, found := problems[kind]; found {
			t.Errorf("%s: the checker found a problem where both sides run main's statement: %s", label, problem)
		}
		if problem, found := unequal[kind]; found {
			t.Errorf("%s: %s", label, problem)
		}
	}
	cutControlReadsPlantedRead(t, database, main, mainReads, label)
}

// cutReadsUnequalArms answers, by the arm's kind, the text of a problem for each meaning arm that
// reads a different number of blocks in reads than in mainReads, two readings of one statement
// (cutReadsArmBlocks): it names both numbers, their ratio and the blocks of the catalogs each
// side's counted runs read. An arm that reads the same blocks on both sides has none.
func cutReadsUnequalArms(reads, mainReads map[string]cutReadsArm) map[string]string {
	problems := make(map[string]string)
	for _, kind := range searchKindsAsked(searchMeaningUnindexedKinds) {
		arm, mainArm := reads[searchMeaningArmKinds[kind]], mainReads[searchMeaningArmKinds[kind]]
		if arm.blocks != mainArm.blocks {
			problems[kind] = fmt.Sprintf("the %s arm reads %.0f blocks as the head's side and %.0f as main's, a ratio of %.3f, want exactly 1; the counted runs read %v blocks of the catalogs as the head's side and %v as main's",
				kind, arm.blocks, mainArm.blocks, arm.blocks/mainArm.blocks, arm.catalogReads, mainArm.catalogReads)
		}
	}
	return problems
}

// cutReadsPlantedRead is the test cutControlReadsPlantedRead plants in the walk of each meaning
// arm: true of every window, through an uncorrelated subquery that counts the rows of projects, a
// table of a few rows in one block. The walk keeps the windows it kept, and the arm reads that
// block once more, beside the thousands it reads.
const cutReadsPlantedRead = "(select count(*) from public.projects planted) >= 0"

// cutControlReadsPlantedRead is the control of the exact comparison of cutControlReadsMainAsHead
// (cutReadsUnequalArms): it plants cutReadsPlantedRead beside the test of the window kind in the
// walk of each meaning arm of a copy of main, main's statement of a search at a cut, by its text,
// which main must hold once for each arm, so that a plant that did not take fails the test. It
// reads the copy as cutReadsArmBlocks reads main, and fails the test unless the comparison, against
// mainReads, the reads of main, finds that every arm of the copy reads more blocks than main's,
// naming the arm and both numbers where it does not; label names the case. As in
// cutControlReadsExtraScan, PostgreSQL plans the subquery as an InitPlan of the walk's own select,
// part of that arm's subtree alone, and runs it once, so each arm reads the block of projects once
// more. Two readings of one statement differed by as few blocks before explainSearchSamples read
// each block of a read stream on its own (explainOneBlockReads), so a comparison that let such a
// difference pass would let this one pass too.
func cutControlReadsPlantedRead(t *testing.T, database *store.Store, main explaintest.Statement, mainReads map[string]cutReadsArm, label string) {
	t.Helper()
	label += ", with a read of projects planted in each arm's walk"
	planted := main
	for _, kind := range searchKindsAsked(searchMeaningUnindexedKinds) {
		walk := cutWalkTest(kind)
		if count := strings.Count(planted.SQL, walk); count != 1 {
			t.Fatalf("%s: main's statement holds %d of the %s arm's walk test %q, want 1: the control has nothing to plant on", label, count, kind, walk)
		}
		planted.SQL = strings.Replace(planted.SQL, walk, walk+" and "+cutReadsPlantedRead, 1)
	}
	reads := cutReadsArmBlocks(t, database, planted)
	unequal := cutReadsUnequalArms(reads, mainReads)
	for _, kind := range searchKindsAsked(searchMeaningUnindexedKinds) {
		copied, mainArm := reads[searchMeaningArmKinds[kind]], mainReads[searchMeaningArmKinds[kind]]
		if problem, found := unequal[kind]; found && copied.blocks > mainArm.blocks {
			t.Logf("%s: the control planted a read of projects in the %s arm's walk, and the comparison found it, %.0f blocks more: %s", label, kind, copied.blocks-mainArm.blocks, problem)
			continue
		}
		t.Errorf("%s: the control planted a read of projects in the %s arm's walk, and the comparison did not find the arm reading more: the copy's arm reads %.0f blocks and main's %.0f",
			label, kind, copied.blocks, mainArm.blocks)
	}
}

// cutReadsPlantedScan is the test cutControlReadsExtraScan plants in the walk of each meaning arm:
// true of every window, through an uncorrelated subquery that scans the whole of embeddings and
// reads each row's vector, which vector_dims detoasts. The walk keeps the windows it kept, and the
// arm reads more.
const cutReadsPlantedScan = "(select count(*) from public.embeddings planted where vector_dims(planted.embedding) > 0) >= 0"

// cutControlReadsExtraScan plants the fault of rule 6 on a copy of head, the head's statement of a
// search at a cut: cutReadsPlantedScan beside the test of the window kind in the walk of each
// meaning arm (searchAsOfWindows), by its text, which head must hold once for each arm, so that a
// plant that did not take fails the test. It reads the copy as cutReadsArmBlocks reads head, and
// fails the test unless rule 6's checker (cutReadsCostProblems), against mainReads, the reads of
// main's statement of the same search at the same cut, finds that every meaning arm of the copy
// reads more blocks than main's, naming the arm and both numbers where it does not; label names
// the case.
//
// The plant lands in each arm. It reads no column of the walk's window, so PostgreSQL plans its
// subquery as an InitPlan of the level of the plan that tests it, the walk's own select, which is
// part of that arm's subtree and of no other arm's, and runs it once, the first time the test is
// made. A node's buffers count those of every node that runs while it runs, an InitPlan among
// them, so the scan's blocks count in the arm's root, which cutReadsArmBlocks sums. The planted
// scan tests no window kind, so meaningArms still keys the arm by its walk's scan of embeddings.
// It reads every window of every kind and project with its vector, where the walk of an arm reads
// the windows of one kind in one project, so it adds to each arm more blocks than the arm's own
// walk reads.
func cutControlReadsExtraScan(t *testing.T, database *store.Store, head explaintest.Statement, mainReads map[string]cutReadsArm, label string) {
	t.Helper()
	label += " control of rule 6 with an extra scan of embeddings in each arm's walk"
	planted := head
	for _, kind := range searchKindsAsked(searchMeaningUnindexedKinds) {
		walk := cutWalkTest(kind)
		if count := strings.Count(planted.SQL, walk); count != 1 {
			t.Fatalf("%s: the head's statement holds %d of the %s arm's walk test %q, want 1: the control has nothing to plant on", label, count, kind, walk)
		}
		planted.SQL = strings.Replace(planted.SQL, walk, walk+" and "+cutReadsPlantedScan, 1)
	}
	reads := cutReadsArmBlocks(t, database, planted)
	problems := cutReadsCostProblems(t, reads, mainReads, label)
	for _, kind := range searchKindsAsked(searchMeaningUnindexedKinds) {
		cutControlReadsFound(t, label, kind, "planted an extra scan of embeddings in the "+kind+" arm's walk", reads, mainReads, problems)
	}
}

// Repeating the issue arm's check catches extra per-window work that the extra-scan control
// plants in the walk instead. The repeated scalar subquery always passes and preserves the
// windows. The copy is judged against the head's own reads of the same search (headReads, from
// cutReadsHold), not against main's: rule 6 lets the head read up to main's blocks, and how far
// main's reads stand above the head's is not fixed. In changed 1 in 2 for every reader of
// TestASearchAtACutReadsNoMoreThanMainWhenNearestItemsFail, main's issue arm read 6709 blocks in
// one database and 7339 in another of the same code, the head's 5244 in both, so a fault the count
// does see can still read fewer blocks than main's. cutReadsHold holds the head to main's reads on
// its own. Each window the arm keeps passed its visibility test and so ran the check, and running
// it again reads at least one block, so the copy must walk as the head walks and read at least one
// more block for each row the head's arm keeps.
func cutControlReadsDoubledCheck(t *testing.T, database *store.Store, head explaintest.Statement, headReads map[string]cutReadsArm, label string) {
	t.Helper()
	label += " control of the read count with the issue arm's check made twice for each window"
	visibility := searchAsOfVisibleItem("issue", "e.id", searchMeaningSeenParam)
	_, after, _ := strings.Cut(head.SQL, cutReadsCheckAnchor(visibility))
	check, _, found := strings.Cut(after, " end as kept")
	planted := head
	planted.SQL = cutReadsPlantBeforeCheck(t, head.SQL, visibility, check+" twice", label)
	if !found || !strings.HasPrefix(check, "(select ") || !strings.HasSuffix(check, ")") {
		t.Fatalf("%s: the issue arm's walk holds no check, a scalar subquery, between its test of a window's visibility and the end of kept: the control has nothing to plant on", label)
	}
	arm := searchMeaningArmKinds["issue"]
	copied, own := cutReadsArmBlocks(t, database, planted)[arm], headReads[arm]
	t.Logf("READ COST %s arm=issue head=%.0f copy=%.0f rows=%.0f head_walk=%.0f copy_walk=%.0f",
		label, own.blocks, copied.blocks, own.rows, own.walk, copied.walk)
	if own.rows <= 0 || copied.walk != own.walk || copied.blocks-own.blocks < own.rows {
		t.Errorf("%s: the copy's issue arm walks %.0f and reads %.0f blocks, want the head's walk of %.0f and at least one block more than the head's %.0f for each of its %.0f rows: the count does not see the check made twice",
			label, copied.walk, copied.blocks, own.walk, own.blocks, own.rows)
	}
}

// The planted count is always nonnegative, so the control preserves the windows while forcing
// a version read before each issue's row filters. The checker must detect the extra reads.
func cutControlReadsVersion(t *testing.T, database *store.Store, head explaintest.Statement, cut asof.Cut, label string) {
	t.Helper()
	label += " control with the issue's version read before the row filters"
	visibility := searchAsOfVisibleItem("issue", "e.id", searchMeaningSeenParam)
	probe := searchAsOfVersionAt("issue", "e.id", "n.body", cut.Literal())
	planted := head
	planted.SQL = cutReadsPlantBeforeCheck(t, head.SQL, visibility, probe, label)
	reads := cutReadsArmBlocks(t, database, planted)
	problem := cutReadsVersionProblem(t, reads, "issue", label)
	arm := reads[searchMeaningArmKinds["issue"]]
	if problem != "" && arm.checked > 0 && arm.versionReads >= arm.checked {
		t.Logf("%s: the control read the issue's version before the row filters, and the checker found it: %s", label, problem)
		return
	}
	t.Errorf("%s: the control read the issue's version before the row filters, and the checker did not find versionReads >= checked: the copy reads %.0f versions for %.0f windows checked; problem %q",
		label, arm.versionReads, arm.checked, problem)
}

// cutReadsCheckAnchor is the SQL that selects an arm's check of a window when its visibility
// test holds (searchAsOfWindows).
func cutReadsCheckAnchor(visibility string) string {
	return "case when " + visibility + " then "
}

// cutReadsPlantBeforeCheck adds a count of probe after the arm's visibility test and before its
// check of a window. The count is always at least zero, so it keeps the same windows. sql must
// hold the anchor once; otherwise it fails the test with label and the count.
func cutReadsPlantBeforeCheck(t *testing.T, sql, visibility, probe, label string) string {
	t.Helper()
	anchor := cutReadsCheckAnchor(visibility)
	if count := strings.Count(sql, anchor); count != 1 {
		t.Fatalf("%s: the statement holds %d of the arm's test of a window's visibility before its check, want 1: the control has nothing to plant on", label, count)
	}
	return strings.Replace(sql, anchor, strings.TrimSuffix(anchor, " then ")+" and (select count(*) from "+probe+") >= 0 then ", 1)
}

// cutControlReadsFound is the end of a control of rule 6 that plants its fault on a copy of the
// head's statement of a search at a cut: it fails the test unless rule 6's checker
// (cutReadsCostProblems) found that the kind arm of the copy reads more blocks than main's, naming
// both numbers where it did not, and logs the problem the checker found where it did. label names
// the case, fault says what the control did to the kind arm, reads is the copy's reads of each
// meaning arm (cutReadsArmBlocks), mainReads main's reads of the same search at the same cut, and
// problems what the checker answered for reads against mainReads.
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
