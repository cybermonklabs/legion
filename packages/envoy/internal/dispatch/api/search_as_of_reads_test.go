// search_as_of_reads_test.go holds what each meaning arm of a search at a past time reads: the
// shared buffers each arm's plan hit and read, against the windows its corpus sets for its test to
// check, the blocks its walk may read and what the arm may read beyond its walk for each window its
// test checks, on a corpus the test makes up with the synthetic corpus's builder
// (as_of_meaning_cost_test.go, newCutReadsCorpus). search_as_of_oracle_test.go holds each arm's
// walk at a cut to main's on the same corpus, by the rules of search_as_of_walk_rules_test.go.
package api

import (
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

var cutReadsCounts = asOfSyntheticCounts{
	projects: 2, issues: 1_600,
	documents: 1_400, files: 1, images: 1, versions: 1, versionedDocuments: 1,
	issueComments: 1_500, documentComments: 20,
	messages: 900, messageAnswers: 50,
	asks: 600, askAnswers: 100, askEdits: 50, askResolutions: 50,
	issueUpdates: 500, issueCloses: 100, issueClaims: 50, issueReleases: 20,
	results: 50, childStatuses: 20, handoffs: 20,
	issueWindows: 1_600, documentWindows: 3_000, commentWindows: 3_000,
	messageWindows: 1_800, askWindows: 1_800,
}

var cutReadsPerWindow = map[string]float64{"issue": 14.4, "ask": 4.2, "message": 5.2}

var cutReadsWalk = map[string]float64{"issue": 3482, "ask": 3799, "message": 3977}

var cutReadsChecked = map[string]int{"issue": 100, "ask": 1000, "message": 1000}

const cutReadsWindowStream = 3 << 32

// TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent holds each meaning arm of a search at a
// past time to checking as many windows as its corpus sets (cutReadsChecked), to a walk of at most
// cutReadsWalk blocks, and to reading at most cutReadsPerWindow blocks beyond its walk for each
// window its test checks (that map says why the bound is the arm's own reads, and why the windows
// checked and the walk have bounds of their own). The corpus is newCutReadsCorpus's at
// cutReadsCounts: the synthetic corpus's (newAsOfSyntheticCorpus), its present tables derived from
// its event log and its keyword table filled as TestAsOfMeaningCostOnASyntheticCorpus builds it,
// with every window embedded before the cut, an hour after the corpus's newest event, so no item
// changed after the cut. Each window's vector is at a cosine of 0.3 to 0.95 with the query's
// (loadCutReadsWindows), so every window passes searchMeaningFloor and each arm joins its item for
// each window it keeps.
//
// It sends a search, of a word no text holds and narrowed to the project with the more issues,
// through the server at the cut alone, with the embeddings project_key fill recorded done, and
// records the meaning statement it sent, bound to the cut as the store sends it
// (cutReadsMeaningStatement): searchAsOfMeaningScopedQuery, the statement the read path picks at
// a cut for one project once the fill is done. It then runs that statement as EXPLAIN (ANALYZE,
// BUFFERS, TIMING OFF, FORMAT JSON) with the arguments it was sent with, under the meaning scan's
// settings (cutReadsArmBlocks), once to warm the buffers and then to count them, and reads each
// meaning arm of the kinds union (meaningArms) for the shared buffers its subtree and its walk hit
// and read and the windows its test checked. A block a node reads twice counts twice, and a hit
// counts as a read does, so the count is the plan's work and not the cache's state. Last it plants
// a second read of the hidden nodes in the ask and message arms' walks, and fails unless the walk's
// bound finds it (cutReadsWalkControl).
func TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent(t *testing.T) {
	t.Parallel()
	built := newCutReadsCorpus(t, cutReadsCounts, false)
	database, cut, project := built.database, built.cut, built.project
	embedder := &fakeEmbedder{vectors: map[string][]float32{searchAtCutQuery: queryVector()}}
	t.Logf("the project searched, %s, holds these windows: %s", project, cutReadsWindowCounts(t, database, project))

	statements := &statementCounter{}
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, tracer: statements, embedder: embedder, cutStatementBound: cutRoutedStatementBound})
	target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {project}}.Encode()
	atCut := cutReadsMeaningStatement(t, statements, handler, target, cut)

	arms := cutReadsArmBlocks(t, database, atCut)
	var table strings.Builder
	writer := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	fmt.Fprintln(writer, "arm\tblocks\trows\twalk\twalk bound\twindows checked\twindows expected\tper window\tper-window bound")
	var problems []string
	for _, kind := range searchKindsAsked(searchMeaningUnindexedKinds) {
		bound, bounded := cutReadsPerWindow[kind]
		if !bounded {
			t.Fatalf("cutReadsPerWindow holds no bound for the %s arm", kind)
		}
		walkBound, walkBounded := cutReadsWalk[kind]
		if !walkBounded {
			t.Fatalf("cutReadsWalk holds no bound for the %s arm", kind)
		}
		want, counted := cutReadsChecked[kind]
		if !counted {
			t.Fatalf("cutReadsChecked holds no count for the %s arm", kind)
		}
		arm := cutReadsArmOf(t, arms, kind)
		fmt.Fprintf(writer, "%s\t%.0f\t%.0f\t%.0f\t%v\t%.0f\t%d\t%.2f\t%v\n",
			kind, arm.blocks, arm.rows, arm.walk, walkBound, arm.checked, want, arm.perWindow(), bound)
		if found := arm.problems(kind, want, walkBound, bound); len(found) > 0 {
			problems = append(problems, found...)
			t.Logf("what the %s arm read, by scan, at the cut:\n%s", kind, arm.reads)
		}
	}
	for _, kind := range searchKindsAsked(searchNoKind &^ searchMeaningUnindexedKinds) {
		if _, held := arms[searchMeaningArmKinds[kind]]; held {
			problems = append(problems, fmt.Sprintf("the cut's plan holds a %s meaning arm, want keyword matching alone for that kind", kind))
		}
	}
	_ = writer.Flush()
	t.Logf("shared buffers hit and read by each meaning arm, the search of %s at the cut %s:\n%s", project, cut, table.String())
	if len(problems) > 0 {
		t.Errorf("at the cut %s", strings.Join(problems, "; "))
	}
	cutReadsWalkControl(t, database, atCut)
}

var cutReadsWalkPlants = []string{"ask", "message"}

func cutReadsWalkControl(t *testing.T, database *store.Store, statement explaintest.Statement) {
	t.Helper()
	planted := statement
	for _, kind := range cutReadsWalkPlants {
		visible := searchAsOfVisibleItem(kind, windowItemUUIDOf("x")+"::text", searchMeaningSeenParam)
		if count := strings.Count(planted.SQL, visible); count != 1 {
			t.Fatalf("the meaning statement holds %d of the %s arm's walk test of a window's post %q, want 1: the control has nothing to plant on", count, kind, visible)
		}
		planted.SQL = strings.Replace(planted.SQL, visible, visible+" and "+visible, 1)
	}
	arms := cutReadsArmBlocks(t, database, planted)
	for _, kind := range cutReadsWalkPlants {
		arm := cutReadsArmOf(t, arms, kind)
		over := fmt.Sprintf("the %s arm's walk read %.0f blocks, over %v", kind, arm.walk, cutReadsWalk[kind])
		if !slices.Contains(arm.problems(kind, cutReadsChecked[kind], cutReadsWalk[kind], cutReadsPerWindow[kind]), over) {
			t.Errorf("the control read the hidden nodes twice in the %s arm's walk, and the walk's bound found nothing: the walk read %.0f blocks, against a bound of %v; by scan:\n%s",
				kind, arm.walk, cutReadsWalk[kind], arm.reads)
			continue
		}
		t.Logf("the control read the hidden nodes twice in the %s arm's walk, and the walk's bound found it: %s", kind, over)
	}
}

var cutReadsSharedIssuesCounts = func() asOfSyntheticCounts {
	counts := cutReadsCounts
	counts.issues, counts.issueWindows = 80, 80
	counts.issueCloses, counts.issueClaims, counts.issueReleases = 40, 20, 10
	return counts
}()

// TestASearchAtACutReadsEachChangedIssueOnceForAllItsWindows holds the ask and message arms of a
// search at a past time, where every issue changed after the cut, to reading each issue as it stood
// at the cut once, and not once for each window of it the arm checks or for each post the arm's
// item map tests: each arm runs its issue read at most once for each issue of the project searched,
// and at least once. It also holds their item maps (searchAsOfPostWindows) to testing the posts of
// the project searched alone, and to reading no row as it stood at the cut, an issue's or a post's
// (cutReadsMapProblems), with two controls of their own: one plants maps that test every post of
// every project (cutReadsMapControl), and one plants the status filter in the ask arm's map
// (cutReadsMapReadControl).
//
// It holds two searches more to the same reads, each narrowed by a filter whose test reads a row
// at the cut (cutReadsFilters): one by the status most of the project's issues hold, which each arm
// reads of a window's issue at the cut (searchAsOfIssueStatus), and one by an updated_since that
// some posts pass and some fail, which the post arms read of a post at the cut through its shadow
// (searchAsOfEditedAt). A filter is a test of each window the walk tests: an arm of the search
// narrowed by the status reads an issue as it stood at the cut at most once more for each window it
// checks, and an item map that tested a filter would read the filter's state once for each post of
// its scope, which the map's check finds. Each filtered search must answer results, as the search
// with no filter must (cutReadsMeaningStatement). Each search is one row of the test's table,
// which holds what the test expects of that search and the control it plants.
//
// On production most of these arms' windows belong to an issue whose updated_at is after the cut,
// so asof.IssueUnchangedAfter fails for it and each read of such an issue at the cut goes to the
// issues shadow, about 22 to 28 blocks; and the ask and message arms test every post of their
// scope in their map, before their walk, of which production holds 10,388 asks and 29,642 messages
// (asOfProductionCounts). The corpus is buildCutReadsCorpus's, as
// TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent's is, with few issues
// (cutReadsSharedIssuesCounts), and every issue's updated_at set after the cut, which sends each
// issue's read to the shadow (the shadow reads the events, none of which is after the cut, so the
// issue at the cut is its present row's and every answer is as before). The issue read is the
// scans of the issues table in the arm's plan other than its present rows' (present_issue;
// cutReadsArmBlocks). The corpus's two projects each hold asks and messages, which the test
// requires, so that a map of every project's posts reads more posts than the project searched
// holds; and every ask is of an issue, which the test requires too, since the ask map reads the
// project of an ask of no issue at the cut, from its document (searchAsOfAskDocumentProject).
// If this test fails because it is brittle, delete it.
func TestASearchAtACutReadsEachChangedIssueOnceForAllItsWindows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	built := newUnsharedCutReadsCorpus(t, cutReadsSharedIssuesCounts)
	database, cut, project, issues := built.database, built.cut, built.project, built.issues
	if _, err := database.Pool.Exec(ctx, `update public.issues set updated_at = $1`, cut.Time().Add(time.Minute)); err != nil {
		t.Fatalf("set every issue's updated_at after the cut: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, "vacuum analyze public.issues"); err != nil {
		t.Fatalf("vacuum public.issues: %v", err)
	}
	t.Logf("the project searched, %s, holds %d issues and these windows: %s", project, issues, cutReadsWindowCounts(t, database, project))
	t.Logf("the tables the cut's plan weighs, as the planner reads them: %s", cutReadsTableStates(t, database))

	embedder := &fakeEmbedder{vectors: map[string][]float32{searchAtCutQuery: queryVector()}}
	statements := &statementCounter{}
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, tracer: statements, embedder: embedder, cutStatementBound: cutRoutedStatementBound})
	posts, others := cutReadsProjectPosts(t, database, project)
	for kind, count := range others {
		if count == 0 {
			t.Fatalf("the corpus holds no %s outside %s: a map of every project's posts would read no more than the project's, so no check of the %s arm's map could fail", kind, project, kind)
		}
	}
	var issueless int
	if err := database.Pool.QueryRow(ctx, `select count(*) from public.asks where issue_key is null`).Scan(&issueless); err != nil {
		t.Fatalf("count the asks of no issue: %v", err)
	}
	if issueless != 0 {
		t.Fatalf("the corpus holds %d asks of no issue, want none: the ask arm's item map reads the project of such an ask at the cut, from its document (searchAsOfAskDocumentProject), which its check of reading no row at the cut would take for a filter's read",
			issueless)
	}
	status, since := cutReadsFilters(t, database, project, cut)
	for _, search := range []struct {
		name       string
		narrowed   url.Values
		statusRead bool
		control    func(statement explaintest.Statement)
	}{
		{name: "the search with no filter",
			control: func(statement explaintest.Statement) { cutReadsMapControl(t, database, statement, posts, project) }},
		{name: "the search narrowed by the status " + status, narrowed: url.Values{"status": {status}}, statusRead: true,
			control: func(statement explaintest.Statement) {
				cutReadsMapReadControl(t, database, statement, cut, posts["ask"], project)
			}},
		{name: "the search narrowed by the updated_since " + since.Format(time.RFC3339Nano),
			narrowed: url.Values{"updated_since": {since.Format(time.RFC3339Nano)}}},
	} {
		query := url.Values{"q": {searchAtCutQuery}, "project": {project}}
		maps.Copy(query, search.narrowed)
		statement := cutReadsMeaningStatement(t, statements, handler, "/api/v1/search/results?"+query.Encode(), cut)
		arms := cutReadsArmBlocks(t, database, statement)
		for _, kind := range []string{"ask", "message"} {
			arm := cutReadsArmOf(t, arms, kind)
			own, mapped := posts[kind]
			mapReads := ""
			if mapped {
				mapReads = fmt.Sprintf("; its item map tested %.0f posts, of the %.0f %s holds, and read an issue as it stood then %.0f times and a shadow's events %.0f times",
					arm.postRows, own, project, arm.mapIssueReads, arm.mapEventReads)
			}
			t.Logf("%s: at the cut the %s arm read %.0f blocks, %.0f of them in its walk, for %.0f windows checked, %.2f blocks a window beyond its walk%s; it read an issue as it stood then %.0f times in all, for the %d issues of %s; by scan:\n%s",
				search.name, kind, arm.blocks, arm.walk, arm.checked, arm.perWindow(), mapReads, arm.issueReads, issues, project, arm.reads)
			most, each := float64(issues), fmt.Sprintf("the %d issues of %s", issues, project)
			if search.statusRead {
				most += arm.checked
				each += fmt.Sprintf(" and the %.0f windows it checked", arm.checked)
			}
			if arm.issueReads > most {
				t.Errorf("%s: at the cut the %s arm read an issue as it stood then %.0f times for the %.0f windows it checked, more than once for each of %s: it read the issue once for each window or each post",
					search.name, kind, arm.issueReads, arm.checked, each)
			}
			if arm.issueReads == 0 {
				t.Errorf("%s: at the cut the %s arm read no issue as it stood then for the %.0f windows it checked, though every issue of %s changed after the cut: it took each issue's present row",
					search.name, kind, arm.checked, project)
			}
			if mapped {
				for _, problem := range cutReadsMapProblems(kind, arm, own, project) {
					t.Errorf("%s: at the cut %s", search.name, problem)
				}
			}
		}
		if search.control != nil {
			search.control(statement)
		}
	}
}

func cutReadsProjectPosts(t *testing.T, database *store.Store, project string) (own, others map[string]float64) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select 'ask', count(*) filter (where coalesce(i.project_key, a.project_key) = $1),
		       count(*) filter (where coalesce(i.project_key, a.project_key) <> $1)
		  from public.asks k
		  left join public.issues i on i.key = k.issue_key
		  left join public.artifacts a on a.id = k.artifact_id
		union all
		select 'message', count(*) filter (where i.project_key = $1), count(*) filter (where i.project_key <> $1)
		  from public.messages m join public.issues i on i.key = m.issue_key
		 where m.deleted_at is null`, project)
	if err != nil {
		t.Fatalf("count the asks and the messages of %s: %v", project, err)
	}
	defer rows.Close()
	own, others = map[string]float64{}, map[string]float64{}
	for rows.Next() {
		var kind string
		var mine, theirs int64
		if err := rows.Scan(&kind, &mine, &theirs); err != nil {
			t.Fatalf("scan the asks and the messages of %s: %v", project, err)
		}
		own[kind], others[kind] = float64(mine), float64(theirs)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the asks and the messages of %s: %v", project, err)
	}
	return own, others
}

func cutReadsFilters(t *testing.T, database *store.Store, project string, cut asof.Cut) (status string, since time.Time) {
	t.Helper()
	ctx := t.Context()
	at := cut.Literal()
	statuses, err := asof.Bind(`
		with issue_status as (
		  select `+searchAsOfIssueStatus("present_issue", at)+` as status
		    from public.issues present_issue
		   where present_issue.project_key = $1
		), most as (
		  select status from issue_status where status is not null group by 1 order by count(*) desc, 1 limit 1
		)
		select most.status, count(*) filter (where s.status = most.status), count(*) filter (where s.status <> most.status)
		  from most, issue_status s
		 group by most.status`, cut)
	if err != nil {
		t.Fatalf("bind the read of the statuses of %s's issues to the cut: %v", project, err)
	}
	var holding, other int
	if err := database.Pool.QueryRow(ctx, statuses, project).Scan(&status, &holding, &other); err != nil {
		t.Fatalf("read the status most issues of %s hold at the cut: %v", project, err)
	}
	if other == 0 {
		t.Fatalf("%d issues of %s hold the status %s at the cut and none holds another, want some: a search narrowed by it would drop no issue's windows",
			holding, project, status)
	}
	written, err := asof.Bind(`
		with written as (
		  select 'comment' as kind, coalesce(`+searchAsOfEditedAt("comments", "c.id")+`, c.created_at) as at
		    from public.comments c
		    left join public.issues i on i.key = c.issue_key
		    left join public.artifacts a on a.id = c.artifact_id
		   where c.deleted_at is null and c.created_at <= `+at+` and coalesce(i.project_key, a.project_key) = $1
		  union all
		  select 'ask', coalesce(`+searchAsOfEditedAt("asks", "k.id")+`, k.created_at)
		    from public.asks k
		    left join public.issues i on i.key = k.issue_key
		    left join public.artifacts a on a.id = k.artifact_id
		   where k.created_at <= `+at+` and coalesce(i.project_key, a.project_key) = $1
		  union all
		  select 'message', coalesce(`+searchAsOfEditedAt("messages", "m.id")+`, m.created_at)
		    from public.messages m join public.issues i on i.key = m.issue_key
		   where m.deleted_at is null and m.created_at <= `+at+` and i.project_key = $1
		), median as (
		  select percentile_disc(0.5) within group (order by at) as at from written
		)
		select written.kind, median.at, count(*) filter (where written.at >= median.at), count(*) filter (where written.at < median.at)
		  from median, written
		 group by written.kind, median.at
		 order by written.kind`, cut)
	if err != nil {
		t.Fatalf("bind the read of the times the posts of %s were last written to the cut: %v", project, err)
	}
	rows, err := database.Pool.Query(ctx, written, project)
	if err != nil {
		t.Fatalf("read the median of the times the posts of %s were last written at the cut: %v", project, err)
	}
	defer rows.Close()
	var median time.Time
	split := map[string]bool{}
	for rows.Next() {
		var kind string
		var after, before int
		if err := rows.Scan(&kind, &median, &after, &before); err != nil {
			t.Fatalf("scan the times the posts of %s were last written at the cut: %v", project, err)
		}
		if after == 0 || before == 0 {
			t.Fatalf("%d %ss of %s were last written at or after %s at the cut and %d before it, want some of each: a search narrowed by it would keep every %s window or none",
				after, kind, project, median, before, kind)
		}
		split[kind] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the median of the times the posts of %s were last written at the cut: %v", project, err)
	}
	for _, kind := range []string{"comment", "ask", "message"} {
		if !split[kind] {
			t.Fatalf("%s holds no %s at the cut, want some written at or after the median of its posts' times and some before", project, kind)
		}
	}
	since, err = time.Parse(time.RFC3339, median.UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatalf("read %s back as the search route reads updated_since: %v", median, err)
	}
	return status, since
}

func cutReadsMapProblems(kind string, arm cutReadsArm, own float64, project string) []string {
	var problems []string
	switch {
	case arm.postRows == 0:
		problems = append(problems, fmt.Sprintf("the %s arm's item map read no post of its kind: no scan of %s's table in the map's plan hands its posts up to its test",
			kind, kind))
	case arm.postRows > own:
		problems = append(problems, fmt.Sprintf("the %s arm's item map tested %.0f posts, more than the %.0f of its kind %s holds: it tested the posts of other projects",
			kind, arm.postRows, own, project))
	}
	if read := cutReadsMapReads(kind, arm); read != "" {
		problems = append(problems, read)
	}
	return problems
}

func cutReadsMapReads(kind string, arm cutReadsArm) string {
	if arm.mapIssueReads == 0 && arm.mapEventReads == 0 {
		return ""
	}
	return fmt.Sprintf("the %s arm's item map read an issue as it stood then %.0f times and a shadow's events %.0f times for the %.0f posts it tested: it read a filter's state at the cut for each post of its scope, and not in its test of each window",
		kind, arm.mapIssueReads, arm.mapEventReads, arm.postRows)
}

func cutReadsMapControl(t *testing.T, database *store.Store, statement explaintest.Statement, own map[string]float64, project string) {
	t.Helper()
	planted := statement
	for _, test := range []string{searchAsOfAsksOfProject, searchAsOfMessagesOfProject} {
		if count := strings.Count(planted.SQL, test); count != 1 {
			t.Fatalf("the meaning statement holds %d of the item map's project test %q, want 1: the control has nothing to plant on", count, test)
		}
		planted.SQL = strings.Replace(planted.SQL, test, "true", 1)
	}
	arms := cutReadsArmBlocks(t, database, planted)
	for _, kind := range []string{"ask", "message"} {
		arm := cutReadsArmOf(t, arms, kind)
		problems := cutReadsMapProblems(kind, arm, own[kind], project)
		if len(problems) == 0 {
			t.Errorf("the control made the %s arm's item map test every post of every project, and its bound found nothing: the map tested %.0f posts, and %s holds %.0f",
				kind, arm.postRows, project, own[kind])
			continue
		}
		t.Logf("the control made the %s arm's item map test every post of every project, and its bound found it: %s", kind, problems[0])
	}
}

func cutReadsMapReadControl(t *testing.T, database *store.Store, statement explaintest.Statement, cut asof.Cut, own float64, project string) {
	t.Helper()
	if count := strings.Count(statement.SQL, searchAsOfAsksOfProject); count != 1 {
		t.Fatalf("the meaning statement holds %d of the ask map's project test %q, want 1: the control has nothing to plant on", count, searchAsOfAsksOfProject)
	}
	filter := searchStatusFilter(searchAsOfIssueStatusOf("k.issue_key", cut.Literal()))
	planted := statement
	planted.SQL = strings.Replace(statement.SQL, searchAsOfAsksOfProject, searchAsOfAsksOfProject+filter, 1)
	arm := cutReadsArmOf(t, cutReadsArmBlocks(t, database, planted), "ask")
	read := cutReadsMapReads("ask", arm)
	if read == "" || !slices.Contains(cutReadsMapProblems("ask", arm, own, project), read) {
		t.Errorf("the control planted the status filter in the ask arm's item map, and its bound found no read of a row at the cut: the map tested %.0f posts and read an issue as it stood then %.0f times and a shadow's events %.0f times",
			arm.postRows, arm.mapIssueReads, arm.mapEventReads)
		return
	}
	t.Logf("the control planted the status filter in the ask arm's item map, and its bound found it: %s", read)
}

func loadCutReadsWindows(t *testing.T, database *store.Store, corpus *asOfSyntheticCorpus, identity string) {
	t.Helper()
	ctx := t.Context()
	kinds := corpus.windowKinds()
	random := rand.New(rand.NewPCG(asOfSyntheticSeed, cutReadsWindowStream))
	components := make([]float64, embed.Dimension-1)
	vector := make([]byte, 4+4*embed.Dimension)
	binary.BigEndian.PutUint16(vector, embed.Dimension)
	kind, index := 0, 0
	rows := pgx.CopyFromFunc(func() ([]any, error) {
		for kind < len(kinds) && index == kinds[kind].count {
			kind, index = kind+1, 0
		}
		if kind == len(kinds) {
			return nil, nil
		}
		of := kinds[kind]
		window := of.window(index%of.owners, index/of.owners+1, random)
		index++
		similarity := 0.3 + 0.65*random.Float64()
		asOfSyntheticUnit(random, components)
		binary.BigEndian.PutUint32(vector[4:], math.Float32bits(float32(similarity)))
		rest := math.Sqrt(1 - similarity*similarity)
		for component, value := range components {
			binary.BigEndian.PutUint32(vector[8+4*component:], math.Float32bits(float32(rest*value)))
		}
		return corpus.windowRow(random, of.kind, window, identity, vector), nil
	})
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the load of the windows: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var before int
	if err := tx.QueryRow(ctx, `select count(*) from public.embeddings`).Scan(&before); err != nil {
		t.Fatalf("count the rows of embeddings before the load of the windows: %v", err)
	}
	if before != 0 {
		t.Fatalf("embeddings holds %d rows before the load of the windows, want none, so that truncating it drops nothing", before)
	}
	if _, err := tx.Exec(ctx, `truncate public.embeddings`); err != nil {
		t.Fatalf("truncate embeddings before the load of the windows: %v", err)
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"public", "embeddings"}, asOfSyntheticWindowColumns, rows); err != nil {
		t.Fatalf("load the windows: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the load of the windows: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `vacuum full public.embeddings`); err != nil {
		t.Fatalf("rewrite embeddings after the load of the windows: %v", err)
	}
}

type cutReadsCorpus struct {
	database *store.Store
	cut      asof.Cut
	project  string
	issues   int
}

func newCutReadsCorpus(t *testing.T, counts asOfSyntheticCounts, ties bool) cutReadsCorpus {
	t.Helper()
	return readCutReadsCorpus(t, storetest.OpenFilled(t, cutReadsCorpusFilled(t, counts, ties)))
}

func cutReadsCorpusFilled(t *testing.T, counts asOfSyntheticCounts, ties bool) storetest.Filled {
	return storetest.Filled{
		Key: fmt.Sprintf("the search-at-a-cut corpus of %+v, ties %t (buildCutReadsCorpus)", counts, ties),
		Fill: func(_ context.Context, database *store.Store) error {
			buildCutReadsCorpus(t, database, counts, ties)
			return nil
		},
	}
}

func newUnsharedCutReadsCorpus(t *testing.T, counts asOfSyntheticCounts) cutReadsCorpus {
	t.Helper()
	database := storetest.Open(t)
	buildCutReadsCorpus(t, database, counts, false)
	return readCutReadsCorpus(t, database)
}

func readCutReadsCorpus(t *testing.T, database *store.Store) cutReadsCorpus {
	t.Helper()
	database.TextVersionsReachMargin = asOfReachMargin
	var project string
	var issues int
	var newest time.Time
	if err := database.Pool.QueryRow(t.Context(), `select project_key, count(*), (select max(created_at) from corpus.events)
		from public.issues group by 1 order by count(*) desc, 1 limit 1`).Scan(&project, &issues, &newest); err != nil {
		t.Fatalf("read the project with the most issues and the newest event: %v", err)
	}
	return cutReadsCorpus{database: database, cut: asof.CutAt(newest.Add(time.Hour)), project: project, issues: issues}
}

func buildCutReadsCorpus(t *testing.T, database *store.Store, counts asOfSyntheticCounts, ties bool) {
	t.Helper()
	ctx := t.Context()
	database.TextVersionsReachMargin = asOfReachMargin
	corpus := newAsOfSyntheticCorpus(t, counts.scaled(1))
	corpus.copyEvents(t, database)
	if derived, _ := deriveAsOfCorpus(t, database); !derived {
		t.Fatalf("derived no present table from corpus.events")
	}
	var project string
	if err := database.Pool.QueryRow(ctx, `select project_key from public.issues group by 1 order by count(*) desc, 1 limit 1`).Scan(&project); err != nil {
		t.Fatalf("read the project with the most issues: %v", err)
	}
	cut := asof.CutAt(time.UnixMicro(corpus.newest).Add(time.Hour))
	dropAsOfSyntheticVectorIndexes(t, database)
	setEmbeddingsTriggers(t, ctx, database, "disable", cutReadsMirrorTriggers...)
	loadCutReadsWindows(t, database, corpus, (&fakeEmbedder{}).Identity())
	if ties {
		for _, kind := range searchKindsAsked(searchMeaningUnindexedKinds) {
			if _, err := database.Pool.Exec(t.Context(), `update public.embeddings set embedding = $2::vector
				where kind = $1 and id in (select id from public.embeddings where kind = $1 and project_key = $3
					order by id limit 40)`,
				searchMeaningArmKinds[kind], embed.Literal(angledVector(0.99, 2)), project); err != nil {
				t.Fatal(err)
			}
		}
	}
	setEmbeddingsTriggers(t, ctx, database, "enable", cutReadsMirrorTriggers...)
	fillTextVersionsPast(t, database, cut)
	asOfSyntheticFinish(t, database, "128MB", 0)
	recordEmbeddingProjectKeyFill(t, database, true)
	if _, err := database.Pool.Exec(ctx, `do $$
		declare
			r record;
		begin
			for r in select c.oid::regclass as rel from pg_class c
				where c.relkind = 'r' and c.relpersistence = 'p'
				  and c.relnamespace::regnamespace::text !~ '^pg_' and c.relnamespace <> 'information_schema'::regnamespace
			loop
				execute format('alter table %s set (autovacuum_enabled = false, toast.autovacuum_enabled = false)', r.rel);
			end loop;
		end $$`); err != nil {
		t.Fatalf("turn autovacuum off for the corpus database's tables: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, "vacuum analyze"); err != nil {
		t.Fatalf("vacuum the corpus database: %v", err)
	}
}

var cutReadsMirrorTriggers = []string{"meaning_vectors_insert", "meaning_vectors_update", "meaning_vectors_clear"}

func cutReadsTableStates(t *testing.T, database *store.Store) string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select c.relname, c.relpages, c.reltuples::bigint, pg_relation_size(c.oid) / 8192, s.n_live_tup, s.n_dead_tup,
		       s.n_tup_upd, s.n_tup_hot_upd, s.vacuum_count, s.autovacuum_count, s.analyze_count, s.autoanalyze_count
		from pg_class c join pg_stat_user_tables s on s.relid = c.oid
		where s.schemaname = 'public'
		  and c.relname in ('artifacts', 'artifact_retirements', 'comments', 'embeddings', 'events', 'graph_nodes', 'issues', 'search_text_versions')
		order by c.relname`)
	if err != nil {
		t.Fatalf("read the tables' states: %v", err)
	}
	defer rows.Close()
	var states []string
	for rows.Next() {
		var name string
		var pages, tuples, blocks, live, dead, updates, hot, vacuums, autovacuums, analyzes, autoanalyzes int64
		if err := rows.Scan(&name, &pages, &tuples, &blocks, &live, &dead, &updates, &hot, &vacuums, &autovacuums, &analyzes, &autoanalyzes); err != nil {
			t.Fatalf("scan the tables' states: %v", err)
		}
		states = append(states, fmt.Sprintf("%s %d pages (%d on disk), %d rows (%d live, %d dead), %d updates (%d HOT), vacuumed %d+%d, analyzed %d+%d",
			name, pages, blocks, tuples, live, dead, updates, hot, vacuums, autovacuums, analyzes, autoanalyzes))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the tables' states: %v", err)
	}
	var holders string
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce(string_agg(backend_type || ' ' || coalesce(state, '') || ' xmin ' || backend_xmin::text, ', '), 'none')
		from pg_stat_activity
		where datname = current_database() and backend_xmin is not null and pid <> pg_backend_pid()`).Scan(&holders); err != nil {
		t.Fatalf("read the sessions that hold a horizon: %v", err)
	}
	return strings.Join(states, "; ") + "; sessions holding a horizon: " + holders
}

func cutReadsWindowCounts(t *testing.T, database *store.Store, project string) string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select kind, count(*) filter (where project_key = $1), count(*) from public.embeddings group by kind order by kind`, project)
	if err != nil {
		t.Fatalf("count the windows of %s: %v", project, err)
	}
	defer rows.Close()
	var counts []string
	for rows.Next() {
		var kind string
		var own, all int
		if err := rows.Scan(&kind, &own, &all); err != nil {
			t.Fatalf("scan the windows of %s: %v", project, err)
		}
		counts = append(counts, fmt.Sprintf("%s %d of %d", kind, own, all))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the windows of %s: %v", project, err)
	}
	return strings.Join(counts, ", ")
}

func searchStatementSent(t *testing.T, statements *statementCounter, handler http.Handler, target, cut, what string,
	match func(sql string) bool, check func(answer displaymodel.SearchResponse) string) explaintest.Statement {
	t.Helper()
	sent := searchStatementAttempt(t, statements, handler, target, cut, what, match, check)
	if sent.prepareErr != nil {
		t.Fatalf("GET %s: its %s ended in its prepare, before its arguments were sent: %v", target, what, sent.prepareErr)
	}
	return sent.statement()
}

// statement leaves out the query mode the store puts in front of a bound statement's arguments
// (store's boundArgs), which is no argument of the statement.
func (s sentStatement) statement() explaintest.Statement {
	args := slices.DeleteFunc(slices.Clone(s.args), func(argument any) bool {
		_, mode := argument.(pgx.QueryExecMode)
		return mode
	})
	return explaintest.Statement{SQL: s.sql, Args: args}
}

func searchStatementAttempt(t *testing.T, statements *statementCounter, handler http.Handler, target, cut, what string,
	match func(sql string) bool, check func(answer displaymodel.SearchResponse) string) sentStatement {
	t.Helper()
	mark := statements.mark()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%.600s", target, response.Code, response.Body.String())
	}
	if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut {
		t.Fatalf("GET %s: %s is %q, want %q", target, contracts.DispatchAsOfHeader, named, cut)
	}
	if problem := check(decodeBody[displaymodel.SearchResponse](t, response)); problem != "" {
		t.Fatalf("GET %s %s", target, problem)
	}
	statements.mu.Lock()
	defer statements.mu.Unlock()
	var matched []sentStatement
	for _, sent := range statements.sent[mark:] {
		if match(sent.sql) {
			matched = append(matched, sent)
		}
	}
	if len(matched) != 1 {
		t.Fatalf("GET %s sent %d %s, want 1", target, len(matched), what)
	}
	return matched[0]
}

func cutReadsMeaningStatement(t *testing.T, statements *statementCounter, handler http.Handler, target string, cut asof.Cut) explaintest.Statement {
	t.Helper()
	return searchStatementSent(t, statements, handler, withAsOf(t, target, cut), cut.String(), "meaning statements",
		func(sql string) bool { return strings.Contains(sql, "meaning_message_candidates") },
		cutRoutedPageCheck(0))
}

type cutReadsArm struct {
	blocks, rows                 float64
	walk, checked                float64
	issueReads, versionReads     float64
	postRows                     float64
	mapIssueReads, mapEventReads float64
	reads                        string
	catalogReads                 []int64
}

var cutReadsPostTables = map[string]string{"ask_part": "asks", "message_block": "messages"}

var cutReadsVersionTables = map[string]string{"issue": "search_text_versions"}

const cutReadsItemMap = "CTE item_tests"

func (a cutReadsArm) perWindow() float64 {
	if a.checked == 0 {
		return 0
	}
	return (a.blocks - a.walk) / a.checked
}

func (a cutReadsArm) problems(kind string, want int, walkBound, perWindowBound float64) []string {
	var found []string
	if a.checked != float64(want) {
		found = append(found, fmt.Sprintf("the %s arm checked %.0f windows, not the %d its corpus sets", kind, a.checked, want))
	}
	if a.walk > walkBound {
		found = append(found, fmt.Sprintf("the %s arm's walk read %.0f blocks, over %v", kind, a.walk, walkBound))
	}
	if a.perWindow() > perWindowBound {
		found = append(found, fmt.Sprintf("the %s arm read %.2f blocks beyond its walk for each of the %.0f windows it checked, over %v",
			kind, a.perWindow(), a.checked, perWindowBound))
	}
	return found
}

var cutReadsWalkLevel = regexp.MustCompile(`^e(_[0-9]+)?$`)

func explainSearch(t *testing.T, database *store.Store, statement explaintest.Statement, scan []string, options, what string, runs int) json.RawMessage {
	t.Helper()
	plan, _ := explainSearchSamples(t, database, statement, scan, options, what, runs-1, 1)
	return plan
}

const explainSearchStatement = "explain_search_statement"

const explainOneBlockReads = "set local io_combine_limit = 1"

func explainSearchSamples(t *testing.T, database *store.Store, statement explaintest.Statement, scan []string, options, what string, warmups, countedRuns int) (json.RawMessage, []int64) {
	t.Helper()
	ctx := t.Context()
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the connection the %s is explained on: %v", what, err)
	}
	defer connection.Release()
	types, literals := statementLiterals(t, connection, statement.SQL, statement.Args)
	tx, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction the %s is explained in: %v", what, err)
	}
	defer func() {
		cleanup := context.WithoutCancel(ctx)
		_ = tx.Rollback(cleanup)
		if err := connection.Conn().Deallocate(cleanup, explainSearchStatement); err != nil {
			t.Errorf("deallocate the %s: %v", what, err)
		}
	}()
	fenced := explainCountsBuffers(options)
	settings := append(searchScanSettings(scan, time.Minute), "set local jit = off", "set local plan_cache_mode = force_custom_plan")
	if fenced {
		settings = append(settings, explainOneBlockReads)
	}
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	if countedRuns > 1 {
		explainHoldPlannerInputs(t, tx, what)
	}
	var fence explainFence
	if fenced {
		fence = newExplainFence(t, tx, what)
	}
	prepare, execute := "prepare "+explainSearchStatement, "execute "+explainSearchStatement
	if len(types) > 0 {
		prepare += "(" + strings.Join(types, ", ") + ")"
		execute += "(" + strings.Join(literals, ", ") + ")"
	}
	if _, err := tx.Exec(ctx, prepare+" as "+statement.SQL); err != nil {
		t.Fatalf("prepare the %s: %v", what, err)
	}
	explain := "explain (" + options + ", format json) " + execute
	var message []string
	send := func(statement string) int {
		message = append(message, statement)
		return len(message) - 1
	}
	var checkAt int
	var explained, reads []int
	if fenced {
		send(fence.lock)
		checkAt = send(fence.check)
		send(fence.catalogBlocks)
	}
	for range warmups {
		send(explain)
	}
	if fenced {
		reads = append(reads, send(fence.catalogBlocks))
	}
	for range countedRuns {
		explained = append(explained, send(explain))
		if fenced {
			reads = append(reads, send(fence.catalogBlocks))
		}
	}
	results, err := tx.Conn().PgConn().Exec(ctx, strings.Join(message, ";\n")).ReadAll()
	if err != nil {
		t.Fatalf("run the message the %s is explained in: %v", what, err)
	}
	if len(results) != len(message) {
		t.Fatalf("the message the %s is explained in answered %d of its %d statements", what, len(results), len(message))
	}
	var catalogReads []int64
	if fenced {
		if unlocked := results[checkAt].Rows; len(unlocked) > 0 {
			names := make([]string, len(unlocked))
			for at, row := range unlocked {
				names[at] = string(row[0])
			}
			t.Fatalf("the transaction the %s is explained in holds no AccessShareLock on %s after it read every TOAST table, so a reset of the backend's caches could land in a counted run",
				what, strings.Join(names, ", "))
		}
		for run := range countedRuns {
			catalogReads = append(catalogReads, explainCatalogBlocks(t, results[reads[run+1]], what)-explainCatalogBlocks(t, results[reads[run]], what))
		}
	}
	var chosen json.RawMessage
	var work []explaintest.Node
	fewest := math.Inf(1)
	for _, answer := range explained {
		plan := explaintest.OnePlan(t, explainMessageValue(t, results[answer], what))
		if countedRuns == 1 {
			chosen = plan
			continue
		}
		nodes := explaintest.Nodes(t, plan)
		blocks := nodes[0].SharedHitBlocks + nodes[0].SharedReadBlocks
		for at := range nodes {
			nodes[at].SharedHitBlocks = 0
			nodes[at].SharedReadBlocks = 0
			nodes[at].HeapFetches = 0
		}
		if work == nil {
			work = nodes
		} else if !reflect.DeepEqual(work, nodes) {
			t.Fatalf("two counts of the %s answer different plan or row work:\n%s", what, planWorkDifferences(work, nodes))
		}
		if blocks < fewest {
			chosen, fewest = plan, blocks
		}
	}
	if fenced {
		t.Logf("the counted runs of the %s read %v blocks of the catalogs", what, catalogReads)
	}
	return chosen, catalogReads
}

func explainCountsBuffers(options string) bool {
	for option := range strings.SplitSeq(options, ",") {
		if words := strings.Fields(strings.ToLower(option)); len(words) > 0 && words[0] == "buffers" {
			return len(words) == 1 || !slices.Contains([]string{"off", "false", "0"}, words[1])
		}
	}
	return false
}

type explainFence struct {
	lock, check, catalogBlocks string
}

const explainOwnTables = `c.relkind = 'r' and c.relpersistence <> 't'
		   and c.relnamespace not in ('pg_catalog'::regnamespace, 'information_schema'::regnamespace, 'pg_toast'::regnamespace)`

func newExplainFence(t *testing.T, tx pgx.Tx, what string) explainFence {
	t.Helper()
	var role, catalogs, held string
	var usage bool
	var toast []string
	if err := tx.QueryRow(t.Context(), `
		with toast as (
			select t.oid, t.oid::regclass::text as qualified
			  from pg_class c join pg_class t on t.oid = c.reltoastrelid
			 where `+explainOwnTables+`)
		select quote_ident(current_user), has_schema_privilege('pg_toast', 'USAGE'),
		       (select array_agg(oid order by oid)::text from pg_class where oid < 16384),
		       coalesce((select array_agg(qualified order by oid) from toast), '{}'),
		       coalesce((select array_agg(relation order by relation)::text
		                   from (select oid from toast
		                         union all
		                         select i.indexrelid from pg_index i join toast on toast.oid = i.indrelid) held(relation)), '{}')`,
	).Scan(&role, &usage, &catalogs, &toast, &held); err != nil {
		t.Fatalf("read the TOAST tables and the catalogs that fence the counted runs of the %s: %v", what, err)
	}
	if !usage {
		t.Fatalf("%[1]s is no superuser and holds no USAGE on schema pg_toast, so it may not name a TOAST table, and the counted runs of the %[2]s cannot hold a lock on each: a reset of the backend's catalog caches could land in a count. "+
			"packages/daemon/docker/legion-testpg grants that USAGE in template1 on every start (`grant usage on schema pg_toast to %[1]s`), so a pod that fails here runs a worker image built before that grant: "+
			"the fix is a newer worker image, built from a commit that carries the grant; a person moves that pin, and no edit in this tree does. CI's login is a superuser",
			role, what)
	}
	if len(toast) == 0 {
		t.Fatalf("the database the %s is explained in holds no TOAST table of its own tables, so nothing fences its counted runs", what)
	}
	reads := make([]string, len(toast))
	for at, table := range toast {
		reads[at] = "select 1 from " + table + " where chunk_id = 0"
	}
	return explainFence{
		lock: strings.Join(reads, " union all "),
		check: `select held.relation::regclass::text from unnest('` + held + `'::oid[]) as held(relation)
			 where not exists (select from pg_locks l
			                    where l.pid = pg_backend_pid() and l.locktype = 'relation' and l.mode = 'AccessShareLock'
			                      and l.granted and l.relation = held.relation)
			 order by held.relation`,
		catalogBlocks: `select sum(pg_stat_get_xact_blocks_fetched(catalogs.relation))::bigint from unnest('` + catalogs + `'::oid[]) as catalogs(relation)`,
	}
}

func explainMessageValue(t *testing.T, result *pgconn.Result, what string) []byte {
	t.Helper()
	if len(result.Rows) != 1 || len(result.Rows[0]) != 1 {
		t.Fatalf("a statement of the message the %s is explained in answered %d rows, want one row of one value", what, len(result.Rows))
	}
	return result.Rows[0][0]
}

func explainCatalogBlocks(t *testing.T, result *pgconn.Result, what string) int64 {
	t.Helper()
	blocks, err := strconv.ParseInt(string(explainMessageValue(t, result, what)), 10, 64)
	if err != nil {
		t.Fatalf("read the blocks of the catalogs around a counted run of the %s: %v", what, err)
	}
	return blocks
}

func explainHoldPlannerInputs(t *testing.T, tx pgx.Tx, what string) {
	t.Helper()
	ctx := t.Context()
	rows, err := tx.Query(ctx, `
		select c.oid::regclass::text
		  from pg_class c
		 where `+explainOwnTables+`
		   and has_schema_privilege(c.relnamespace, 'USAGE') and has_table_privilege(c.oid, 'UPDATE')
		 order by c.oid`)
	if err != nil {
		t.Fatalf("list the tables the transaction the %s is explained in holds still: %v", what, err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the tables the transaction the %s is explained in holds still: %v", what, err)
	}
	if len(tables) == 0 {
		t.Fatalf("the transaction the %s is explained in may lock no table, so nothing holds its statistics still between the counted runs", what)
	}
	if _, err := tx.Exec(ctx, "lock table "+strings.Join(tables, ", ")+" in share update exclusive mode"); err != nil {
		t.Fatalf("hold the tables still for the counted runs of the %s: %v", what, err)
	}
}

func planWorkDifferences(first, second []explaintest.Node) string {
	var b strings.Builder
	if len(first) != len(second) {
		fmt.Fprintf(&b, "the first count has %d nodes and the second %d\n", len(first), len(second))
	}
	for at := range max(len(first), len(second)) {
		switch {
		case at >= len(first):
			fmt.Fprintf(&b, "node %d: only in the second count: %#v\n", at, second[at])
		case at >= len(second):
			fmt.Fprintf(&b, "node %d: only in the first count: %#v\n", at, first[at])
		case !reflect.DeepEqual(first[at], second[at]):
			fmt.Fprintf(&b, "node %d:\nfirst:  %#v\nsecond: %#v\n", at, first[at], second[at])
		}
	}
	return b.String()
}

func cutReadsArmBlocks(t *testing.T, database *store.Store, statement explaintest.Statement) map[string]cutReadsArm {
	t.Helper()
	const warmups, countedRuns = 1, 2
	plan, catalogReads := explainSearchSamples(t, database, statement, searchMeaningScan, "analyze, buffers, timing off", "meaning statement", warmups, countedRuns)
	tree := newSearchPlanTree(t, plan)
	catalog := newPlanIndexCatalog(database)
	arms, found := tree.meaningArms(t, catalog)
	if !found {
		t.Fatalf("the meaning statement's plan holds no kinds union:\n%s", explaintest.Outline(t, plan))
	}
	walkLevel := func(at int) bool {
		node := tree.nodes[at]
		return node.Type == "Subquery Scan" && cutReadsWalkLevel.MatchString(node.Alias)
	}
	read := make(map[string]cutReadsArm, len(arms))
	for kind, nodes := range arms {
		root := tree.nodes[nodes[0]]
		arm := cutReadsArm{blocks: root.SharedHitBlocks + root.SharedReadBlocks, rows: root.Rows * root.Loops,
			reads: cutReadsByScan(tree, nodes), catalogReads: catalogReads}
		posts, mapped := cutReadsPostTables[kind]
		versions, counted := cutReadsVersionTables[kind]
		for _, at := range nodes {
			if tree.relationOf(t, at, catalog) == "embeddings" && !tree.underRelation(t, at, "embeddings", catalog) {
				arm.walk += tree.nodes[at].SharedHitBlocks + tree.nodes[at].SharedReadBlocks
			}
		}
		for _, at := range nodes {
			node := tree.nodes[at]
			if walkLevel(at) && !tree.above(at, walkLevel) {
				arm.checked += node.Rows * node.Loops
			}
			relation := tree.relationOf(t, at, catalog)
			if relation == "issues" && !strings.HasPrefix(node.Alias, "present_issue") {
				arm.issueReads += node.Loops
			}
			if counted && relation == versions && tree.physicalScanOf(t, at, relation, catalog) {
				arm.versionReads += node.Loops
			}
			if !mapped || node.SubplanName != cutReadsItemMap {
				continue
			}
			for _, under := range explaintest.Subtree(tree.nodes, at) {
				scan := tree.nodes[under]
				switch relation := tree.relationOf(t, under, catalog); {
				case relation == posts && scan.Subplan == node.Subplan && tree.physicalScanOf(t, under, posts, catalog):
					arm.postRows += scan.Rows * scan.Loops
				case relation == "issues" && !strings.HasPrefix(scan.Alias, "present_issue"):
					arm.mapIssueReads += scan.Loops
				case relation == "events":
					arm.mapEventReads += scan.Loops
				}
			}
		}
		read[kind] = arm
	}
	return read
}

func cutReadsArmOf(t *testing.T, arms map[string]cutReadsArm, kind string) cutReadsArm {
	t.Helper()
	arm := arms[searchMeaningArmKinds[kind]]
	if arm.blocks == 0 || arm.walk == 0 || arm.checked == 0 {
		t.Fatalf("at the cut the %s arm reads %.0f blocks, its walk reads %.0f blocks and its test checks %.0f windows: an arm the plan lacks says nothing of its reads", kind, arm.blocks, arm.walk, arm.checked)
	}
	return arm
}

func cutReadsByScan(tree searchPlanTree, nodes []int) string {
	type scan struct {
		name          string
		blocks, loops float64
	}
	byName := map[string]*scan{}
	for _, at := range nodes {
		node := tree.nodes[at]
		own := node.SharedHitBlocks + node.SharedReadBlocks
		for _, child := range tree.children[at] {
			own -= tree.nodes[child].SharedHitBlocks + tree.nodes[child].SharedReadBlocks
		}
		name := node.String()
		if node.Subplan != "" {
			name += " [" + node.Subplan + "]"
		}
		if byName[name] == nil {
			byName[name] = &scan{name: name}
		}
		byName[name].blocks += own
		byName[name].loops += node.Loops
	}
	scans := slices.SortedFunc(maps.Values(byName), func(a, b *scan) int { return cmp.Compare(b.blocks, a.blocks) })
	var lines strings.Builder
	for _, scan := range scans {
		if scan.blocks > 0 {
			fmt.Fprintf(&lines, "  %8.0f blocks %8.0f loops  %s\n", scan.blocks, scan.loops, scan.name)
		}
	}
	return lines.String()
}
