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
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// cutReadsCounts is the corpus TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent reads, in
// the shape of production's: two projects, with windows of every indexed kind spread over their
// items, and the project searched holding more windows of each meaning kind than the
// arm takes (contracts.SearchKindDepth issue windows, searchWindowCandidates of each other kind),
// as production's largest project did (7,597 issue windows, 13,406 ask windows and 43,297
// message windows, which the present's arms read whole). Document and comment windows keep the
// shared heap and vector graph populated. The other project's windows lie among them at every
// distance, so a walk that
// reads every project's windows passes over them as production's does. The project of each issue
// is the synthetic corpus's skewed pick (busyProject): about seven in ten are the busier project's,
// the one the test searches.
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

// cutReadsPerWindow is the blocks each window meaning arm at the cut may read beyond its walk
// (everything but the scan of embeddings) for each window its test checks. The bound is the arm's
// own reads and not a ratio with the same arm at the present, whose blocks measure its plan and the
// corpus. Each present arm tests the visibility in graph_nodes of each window or post it reads
// before its limit (the issue arm 1,136 times and the ask arm 600), by a sequential scan of
// graph_nodes, 4 blocks, or by one probe of its primary key, 1 block, as the table's statistics
// decide. The present ask arm reads the project's asks and issues whole through a join, a
// fraction of a block a window on this corpus, and on production's every window of that project,
// 13 times as many windows as the arm takes; this corpus cannot hold that shape at a size this
// test can build.
//
// Each arm at the cut tests the item of each window against reads, each once for the whole search,
// of the hidden nodes of its kind through graph_nodes_hidden (searchAsOfHiddenNode), one for each
// set it tests, and reads no block of graph_nodes for each window. Beside that, for each window its
// test checks:
//
//   - the issue arm reads the issue's present row (issues_pkey), its version at the cut
//     (search_text_versions_item_start, searchAsOfVersionAt), its primary document
//     (artifacts_one_primary) and that document's newest version number (artifact_versions);
//   - the ask arm looks the window's post up in its item map and tests whether the post's issue
//     exists at the cut (asof.IssueAtCut, a probe of events_issue_state:
//     searchAsOfAskWindowProject, searchAsOfEntryIssueAtCut).
//
// The ask arm tests a change of a post in that map, which it builds once for the search from one
// read of each post of the project searched, its present row and its version at the cut, keeping
// the post where that version is its present text (searchAsOfPostWindows): the map's reads are
// spread over the windows checked. The ask arm then reads each distinct issue of the windows it
// keeps once, after its walk (searchAsOfKeptIssues).
//
// Measured on this corpus in 30 runs on CI's PostgreSQL 18.6 image, the largest figure of the 30
// runs for each arm, in blocks a window beyond the walk: 12.03 for the issue arm, which took one
// of two plans and read 11.03 in 10 of the runs and 12.03 in the other 20, and 3.55 for the ask
// arm, the same in every run. Each bound is the arm's largest figure with at most 20% on it,
// rounded down to a tenth of a block.
//
// A figure for each window checked, beyond the walk, does not see a regression that only adds
// windows checked, each read as before, or only adds blocks to the walk: neither moves it. So the
// test also holds each arm's windows checked to the count its corpus sets (cutReadsChecked) and
// its walk to cutReadsWalk, all three in cutReadsArm.problems.
var cutReadsPerWindow = map[string]float64{"issue": 14.4, "ask": 4.2}

// cutReadsWalk is the blocks each meaning arm's walk at the cut may read, its scan of embeddings
// (cutReadsArm.walk), which cutReadsPerWindow leaves out. Each walk reads every window of the
// arm's kind that the project searched holds and sorts them: the corpus sets the walk, by the
// windows of the arm's kind and the pages of embeddings that hold them, which are the same on
// every server (loadCutReadsWindows says why). The ask walk reads them by a Bitmap Heap Scan of
// embeddings_kind_project, about 3.1 blocks a window. The issue walk reads them through
// embeddings_vector_model, every covered window of the query's model in the table's order, 13,000
// windows to keep its 1,136: the moved posts' windows, embedded again as comment windows, add
// pages to embeddings, and on a table this small the planner then prices that ordered scan below
// the bitmap scan of the project's issue windows, which it priced lower before them. The ask walk
// also tests the reader's sight of each window's item before it reads its distance
// (searchAsOfPostWindows), through one hashed read of the item kind's nodes that
// searchAsOfVisibleItem holds: an Index Scan of graph_nodes_hidden, under the walk's Bitmap Heap
// Scan of embeddings, 2 blocks on this corpus, whose graph_nodes holds no node that index holds.
// The rest of that walk reads what the oracle's walk (cutMainMeaningQuery) reads, block for block.
// No plan of graph_nodes moves the issue walk.
//
// Measured on this corpus on PostgreSQL 18.7, the same in every run: 4,132 blocks for the issue
// arm and 3,799 for the ask arm, where the oracle's walk of the ask arm read 3,797 in the same
// runs: the 2 blocks more are that Index Scan of graph_nodes_hidden. A bitmap scan of the issue
// windows reads 3,482, which the bound holds too. Each bound is the arm's measure, with nothing on
// it, since no walk moved from run to run: the bound is the smallest that holds every measured
// run, and a second read of the hidden nodes in a walk breaks it (cutReadsWalkControl). A change of
// the corpus, of the walk's plan or of the server's version that moves a walk changes it on purpose
// and must set the bound again from new runs, as a change of the window limit must set
// cutReadsChecked again.
var cutReadsWalk = map[string]float64{"issue": 4132, "ask": 3799}

// cutReadsChecked is the windows each meaning arm checks on the corpus of
// TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent, where every window of the project
// searched passes the arm's test, so the arm checks as many as the search's window limit keeps:
// contracts.SearchKindDepth for the issue arm, searchAsOfMeaningBody's $7, and
// searchWindowCandidates for every other arm, its searchWindowLimit. The project searched holds
// more windows of each meaning kind than that: 1,136 issue and 1,233 ask windows. Measured the
// same in every run under both plans of graph_nodes.
//
// The counts are literals, and not read from those constants, on purpose: a change of the
// search's window limit changes these counts and the blocks each arm reads, and so fails the test
// until the change updates these counts, and the bounds beside them, on purpose. A raise of
// searchWindowCandidates to 2,000, for one, makes the ask arm check 1,233 windows.
var cutReadsChecked = map[string]int{"issue": 100, "ask": 1000}

// cutReadsWindowStream is the second seed of the random stream the windows' vectors take, apart
// from the streams the corpus's items, events and windows take (asOfSyntheticWindowStream).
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
// counts as a read does, so the count is the plan's work and not the cache's state. The plan holds
// no document arm, since a search at a cut finds documents by their words alone, and its comment
// arm is the moved posts' (searchAsOfMovedCommentArm), which reads their copies and no comment
// window. Last it plants a second read of the hidden nodes in the ask arm's walk, and fails unless
// the walk's bound finds it (cutReadsWalkControl).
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
	scoped, err := asof.Bind(searchAsOfMeaningScopedQuery(store.TextVersions{Cut: cut.Time()}, true, searchKinds(0)), cut)
	if err != nil {
		t.Fatalf("bind searchAsOfMeaningScopedQuery to the cut: %v", err)
	}
	if atCut.SQL != scoped {
		t.Fatalf("the search of %s at the cut ran a meaning statement other than searchAsOfMeaningScopedQuery, the statement the read path picks at a cut for one project once the fill is done", project)
	}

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
	if _, held := arms[searchMeaningArmKinds["document"]]; held {
		problems = append(problems, "the cut's plan holds a document meaning arm, want keyword matching alone for documents")
	}
	if _, held := arms[searchMeaningArmKinds["comment"]]; held {
		problems = append(problems, "the cut's plan holds a comment window arm, want comments found by meaning as moved posts alone")
	}
	if _, held := arms[movedCommentArm]; !held {
		problems = append(problems, "the cut's plan holds no moved posts' arm (searchAsOfMovedCommentArm), want the comment kind's meaning arm over moved_comment_vectors")
	}
	_ = writer.Flush()
	t.Logf("shared buffers hit and read by each meaning arm, the search of %s at the cut %s:\n%s", project, cut, table.String())
	if len(problems) > 0 {
		t.Errorf("at the cut %s", strings.Join(problems, "; "))
	}
	cutReadsWalkControl(t, database, atCut)
}

// cutReadsWalkPlants is the arms whose walk cutReadsWalkControl plants its read in: the ask arm,
// whose walk tests each window's post against the hidden nodes of its kind
// (searchAsOfPostWindows' windowFilter).
var cutReadsWalkPlants = []string{"ask"}

// cutReadsWalkControl plants, on a copy of statement, a second read of the hidden nodes of the
// ask arm's kind in that arm's walk: the walk's test of a window's post (searchAsOfVisibleItem,
// bound in the walk as searchAsOfPostWindows' windowFilter), made twice. statement must hold that
// test once, so that a plant that did not take fails the test. PostgreSQL plans each copy of the
// test as a hashed subplan of its own under the walk's scan of embeddings, so the walk reads the
// hidden nodes' index (graph_nodes_hidden) once more, 2 blocks on this corpus, and keeps the
// windows it kept. It reads the copy as cutReadsArmBlocks reads statement, and fails the test
// unless the arm's bounds (cutReadsArm.problems) find its walk over cutReadsWalk, naming the arm
// and its walk where they do not: a walk bound with slack for such a read, or a count that missed
// it, would pass the regression the plant makes.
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

// cutReadsSharedIssuesCounts is cutReadsCounts with few issues, so that each issue of the project
// searched holds many ask windows: the project searched holds 52 of the 80 issues, while the
// corpus still holds 1,800 ask windows.
var cutReadsSharedIssuesCounts = func() asOfSyntheticCounts {
	counts := cutReadsCounts
	counts.issues, counts.issueWindows = 80, 80
	counts.issueCloses, counts.issueClaims, counts.issueReleases = 40, 20, 10
	return counts
}()

// TestASearchAtACutReadsEachChangedIssueOnceForAllItsWindows holds the ask arm of a search at a
// past time, where every issue changed after the cut, to reading each issue as it stood at the cut
// once, and not once for each window of it the arm checks or for each post the arm's item map
// tests: the arm runs its issue read at most once for each issue of the project searched, and at
// least once. It also holds its item map (searchAsOfPostWindows) to testing the posts of the
// project searched alone, and to reading no row as it stood at the cut, an issue's or a post's
// (cutReadsMapProblems), with two controls of its own: one plants a map that tests every post of
// every project (cutReadsMapControl), and one plants the status filter in the map
// (cutReadsMapReadControl).
//
// It holds two searches more to the same reads, each narrowed by a filter whose test reads a row
// at the cut (cutReadsFilters): one by the status most of the project's issues hold, which the arm
// reads of a window's issue at the cut (searchAsOfIssueStatus), and one by an updated_since that
// some posts pass and some fail, which the arm reads of a post at the cut through its shadow
// (searchAsOfEditedAt). A filter is a test of each window the walk tests: an arm of the search
// narrowed by the status reads an issue as it stood at the cut at most once more for each window it
// checks, and an item map that tested a filter would read the filter's state once for each post of
// its scope, which the map's check finds. Each filtered search must answer results, as the search
// with no filter must (cutReadsMeaningStatement). Each search is one row of the test's table,
// which holds what the test expects of that search and the control it plants.
//
// On production most of the arm's windows belong to an issue whose updated_at is after the cut,
// so asof.IssueUnchangedAfter fails for it and each read of such an issue at the cut goes to the
// issues shadow, about 22 to 28 blocks; and the ask arm tests every post of its scope in its map,
// before its walk, of which production holds 10,388 asks (asOfProductionCounts). The corpus is
// buildCutReadsCorpus's, as TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent's is, with few
// issues (cutReadsSharedIssuesCounts), and every issue's updated_at set after the cut, which sends
// each issue's read to the shadow (the shadow reads the events, none of which is after the cut, so
// the issue at the cut is its present row's and every answer is as before). The issue read is the
// scans of the issues table in the arm's plan other than its present rows' (present_issue;
// cutReadsArmBlocks). The corpus's two projects each hold asks, which the test requires, so that a
// map of every project's posts reads more posts than the project searched holds; and every ask is
// of an issue, which the test requires too, since the ask map reads the project of an ask of no
// issue at the cut, from its document (searchAsOfAskDocumentProject).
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
	// Each row is one search and what the test expects of it: name names it in the log and in a
	// failure; narrowed is the filter it adds to the search of project, none in the first row;
	// statusRead is whether its filter reads the issue of each window an arm checks as it stood at
	// the cut (searchAsOfIssueStatus); and control, where it is set, plants a fault of the item
	// maps' bounds on a copy of its meaning statement.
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
		for _, kind := range []string{"ask"} {
			arm := cutReadsArmOf(t, arms, kind)
			own, mapped := posts[kind]
			mapReads := ""
			if mapped {
				mapReads = fmt.Sprintf("; its item map tested %.0f posts, of the %.0f %s holds, and read an issue as it stood then %.0f times and a shadow's events %.0f times",
					arm.postRows, own, project, arm.mapIssueReads, arm.mapEventReads)
			}
			t.Logf("%s: at the cut the %s arm read %.0f blocks, %.0f of them in its walk, for %.0f windows checked, %.2f blocks a window beyond its walk%s; it read an issue as it stood then %.0f times in all, for the %d issues of %s; by scan:\n%s",
				search.name, kind, arm.blocks, arm.walk, arm.checked, arm.perWindow(), mapReads, arm.issueReads, issues, project, arm.reads)
			// Each arm reads the issue of the windows it keeps once, and the status filter reads the
			// issue of each window the test checks once more.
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

// cutReadsProjectPosts is how many asks project holds, by the arm that reads them ("ask"), and how
// many every other project holds: an ask of an issue is of its issue's project, and an ask of no
// issue of its document's.
func cutReadsProjectPosts(t *testing.T, database *store.Store, project string) (own, others map[string]float64) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select 'ask', count(*) filter (where coalesce(i.project_key, a.project_key) = $1),
		       count(*) filter (where coalesce(i.project_key, a.project_key) <> $1)
		  from public.asks k
		  left join public.issues i on i.key = k.issue_key
		  left join public.artifacts a on a.id = k.artifact_id`, project)
	if err != nil {
		t.Fatalf("count the asks of %s: %v", project, err)
	}
	defer rows.Close()
	own, others = map[string]float64{}, map[string]float64{}
	for rows.Next() {
		var kind string
		var mine, theirs int64
		if err := rows.Scan(&kind, &mine, &theirs); err != nil {
			t.Fatalf("scan the asks of %s: %v", project, err)
		}
		own[kind], others[kind] = float64(mine), float64(theirs)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the asks of %s: %v", project, err)
	}
	return own, others
}

// cutReadsFilters is a status and an updated_since by which a search of project at cut keeps some
// windows of each arm the filter tests and drops others, each read as the arms' filters read it at
// the cut: status, the status most of project's issues hold at the cut (searchAsOfIssueStatus),
// and since, the median of the times project's comments and asks were last written as they stood
// at the cut, the edited_at their shadow holds then (searchAsOfEditedAt), else their created_at. A
// comment or an ask is of project where its issue is, or, of no issue, where its document is; a
// moved post is a comment of its issue; a post made after the cut, and a comment a delete marks,
// are left out, as the arms leave them out.
//
// It fails the test unless some of project's issues hold status at the cut and some hold another
// status, and unless, of each kind of post, some of project's posts of that kind were written at
// or after since and some before: a filter that splits no issue, or no post of a kind, keeps every
// window of an arm or none, and a search narrowed by it tests no filter there. since is read back
// from its RFC 3339 text, as the search route reads updated_since (parseSearchFilters), so the
// arguments a statement takes from it are the route's own.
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
	for _, kind := range []string{"comment", "ask"} {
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

// cutReadsMapProblems is how the item map of the ask arm, of kind, broke its bounds
// in a search of project, one phrase each, or none: it read no post (cutReadsArm.postRows), so the
// count found no scan of the posts' table in the map's plan; it read more posts than own, the posts
// of that kind project holds (cutReadsProjectPosts), so it tested the posts of other projects; or
// it read a row as it stood at the cut (cutReadsMapReads).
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

// cutReadsMapReads is cutReadsMapProblems' phrase for an item map of the ask arm,
// of kind, that read a row as it stood at the cut, an issue's or a post's
// (cutReadsArm.mapIssueReads, mapEventReads), or "" for a map that read none: such a map read a
// filter's state at the cut once for each post of its scope, where the walk's test of each window
// (searchAsOfPostWindows' held) reads it once for each window it tests.
func cutReadsMapReads(kind string, arm cutReadsArm) string {
	if arm.mapIssueReads == 0 && arm.mapEventReads == 0 {
		return ""
	}
	return fmt.Sprintf("the %s arm's item map read an issue as it stood then %.0f times and a shadow's events %.0f times for the %.0f posts it tested: it read a filter's state at the cut for each post of its scope, and not in its test of each window",
		kind, arm.mapIssueReads, arm.mapEventReads, arm.postRows)
}

// cutReadsMapControl plants, on a copy of statement, the meaning statement of a search of project,
// an item map of the ask arm that tests every post of every project: the map's project test in
// the statement of one project (searchAsOfAsksOfProject) made true. It runs the copy as
// cutReadsArmBlocks runs statement, which answers as statement does, since each walk reads the
// windows of project alone; and it fails the test unless cutReadsMapProblems finds the arm's map
// over its bound on the copy. own is the posts of each kind project holds (cutReadsProjectPosts).
func cutReadsMapControl(t *testing.T, database *store.Store, statement explaintest.Statement, own map[string]float64, project string) {
	t.Helper()
	planted := statement
	if count := strings.Count(planted.SQL, searchAsOfAsksOfProject); count != 1 {
		t.Fatalf("the meaning statement holds %d of the item map's project test %q, want 1: the control has nothing to plant on", count, searchAsOfAsksOfProject)
	}
	planted.SQL = strings.Replace(planted.SQL, searchAsOfAsksOfProject, "true", 1)
	arms := cutReadsArmBlocks(t, database, planted)
	for _, kind := range []string{"ask"} {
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

// cutReadsMapReadControl plants, on a copy of statement, the meaning statement of a search of
// project at cut narrowed by a status, the status filter in the ask arm's item map: the filter over
// the status at the cut of the ask's issue (searchStatusFilter over searchAsOfIssueStatusOf of
// k.issue_key), after the map's project test (searchAsOfAsksOfProject). The copy's map reads the
// issue of each ask it tests as it stood at the cut, and tests the asks of project alone, as
// statement's does. It runs the copy as cutReadsArmBlocks runs statement, and fails the test
// unless cutReadsMapProblems gives the phrase of a map that read a row at the cut
// (cutReadsMapReads) for the copy's ask arm. own is the asks project holds (cutReadsProjectPosts).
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

// loadCutReadsWindows writes one row of embeddings for each window of corpus (windowKinds), as
// copyWindows writes the synthetic corpus's windows (asOfSyntheticCorpus.windowRow), but with a
// vector whose cosine with queryVector() is drawn from 0.3 to 0.95: its first component that
// cosine, and the rest a random direction of the length that makes it a unit vector.
//
// It writes them with one COPY, in that order, into embeddings truncated in the same transaction,
// then rewrites embeddings (VACUUM FULL), so that the rows lie on the same pages of embeddings on
// every server and at any time. A COPY extends a table through a bulk-insert state, by more pages
// each time, up to the buffers the backend may still pin: its share of shared_buffers over
// max_connections and the server's other processes, less the pins it holds (PostgreSQL 18's
// MaxProportionalPins and GetAdditionalPinLimit, bufmgr.c, and RelationAddBlocks, hio.c). Into a
// table whose storage the transaction did not make, once it has used the pages of one extension it
// asks the free space map for a page, which can answer an earlier page whose space is left, so
// where the COPY backfills an earlier page moves with those two settings, and with it the pages
// each walk reads (cutReadsWalk). On CI's image such a COPY of the windows of cutReadsCounts left
// the walk of the ask arm 3,799 blocks where the server allowed one backend 14 pins
// (max_connections 1,039 with shared_buffers 128MB, or 400 with 52MB), and 3,802 where it allowed
// 34 (max_connections 400 with 128MB, or 1,039 with 300MB). An INSERT has no bulk-insert state,
// but it keeps its page in the backend's storage
// manager, which a DROP DATABASE anywhere on the server resets mid-statement (its
// PROCSIGNAL_BARRIER_SMGRRELEASE), and then asks the free space map too.
//
// The truncate gives embeddings new storage in the load's transaction, so the COPY consults no free
// space map (copyfrom.c, TABLE_INSERT_SKIP_FSM) and puts each row on the page it fills or on the
// next, keeping that page in its bulk-insert state: the rows lie in the order they were drawn,
// whatever the server allows a backend to pin. The settings decide only how many empty pages the
// last extension leaves at the end, which the rewrite drops. The truncate drops no window: the
// load fails unless embeddings is empty before it. It also fires embeddings' two TRUNCATE
// triggers, search_coverage_embeddings_truncate, which zeroes the window kinds' coverage counts
// and refreshes each issue's, and meaning_vectors_truncate, which empties meaning_vectors; the
// COPY's own insert triggers count every window again, and meaning_vectors is empty here.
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

// cutReadsCorpus is a corpus newCutReadsCorpus answers: its database, the cut, an hour after its
// newest event, the project that holds the most issues, which each test of it searches, and how
// many issues that project holds.
type cutReadsCorpus struct {
	database *store.Store
	cut      asof.Cut
	project  string
	issues   int
}

// newCutReadsCorpus answers a database of its own that holds the corpus buildCutReadsCorpus builds
// at counts and ties, cloned from a template of that corpus (cutReadsCorpusFilled).
func newCutReadsCorpus(t *testing.T, counts asOfSyntheticCounts, ties bool) cutReadsCorpus {
	t.Helper()
	return readCutReadsCorpus(t, storetest.OpenFilled(t, cutReadsCorpusFilled(t, counts, ties)))
}

// cutReadsCorpusFilled is the template of the corpus buildCutReadsCorpus builds at counts and ties,
// which the first test to ask for it builds (storetest.OpenFilled), so the tests of this file and
// of search_as_of_oracle_test.go that read the same corpus share one build. t is the test that asks
// for it, which fails where its build fails.
func cutReadsCorpusFilled(t *testing.T, counts asOfSyntheticCounts, ties bool) storetest.Filled {
	return storetest.Filled{
		Key: fmt.Sprintf("the search-at-a-cut corpus of %+v, ties %t (buildCutReadsCorpus)", counts, ties),
		Fill: func(_ context.Context, database *store.Store) error {
			buildCutReadsCorpus(t, database, counts, ties)
			return nil
		},
	}
}

// newUnsharedCutReadsCorpus is newCutReadsCorpus, with no ties, for a corpus only one test reads: it
// builds the corpus in that test's own database, where a template would add its copy to the build.
func newUnsharedCutReadsCorpus(t *testing.T, counts asOfSyntheticCounts) cutReadsCorpus {
	t.Helper()
	database := storetest.Open(t)
	buildCutReadsCorpus(t, database, counts, false)
	return readCutReadsCorpus(t, database)
}

// readCutReadsCorpus is the corpus buildCutReadsCorpus built in database, read back from it: no step
// of the build writes an issue's project, and corpus.events keeps the times the corpus wrote.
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

// buildCutReadsCorpus builds, in database, the corpus the tests of this file and of
// search_as_of_oracle_test.go read: the synthetic corpus (newAsOfSyntheticCorpus) at counts, its
// present tables derived from its event log, and every window of it embedded before the cut, an
// hour after the corpus's newest event, so that no item changed after the cut, under the stand-in
// embedder's identity (fakeEmbedder) and at a cosine of 0.3 to 0.95 with the query's vector
// (loadCutReadsWindows). With ties, forty windows of each meaning kind of the project with the
// most issues take one vector, nearer the query's than any other, before the vector indexes are
// built. The windows are written with the triggers that copy them into meaning_vectors and the
// embeddings mirror turned off (cutReadsLoadTriggers says why), and the message windows are then
// carried to their comment twins and copies as release 1's copy carries them (carryCorpusWindows,
// requireCorpusPostsCarried). It then fills the keyword table past the cut
// (fillTextVersionsPast), builds the vector indexes again (asOfSyntheticFinish), records the
// embeddings project_key fill done, turns autovacuum off for every table of its database outside
// the system catalogs, then vacuums and analyzes every table so later vacuums cannot change
// index-only scans' reads.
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
	setEmbeddingsTriggers(t, ctx, database, "disable", cutReadsLoadTriggers...)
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
	carryCorpusWindows(t, database)
	setEmbeddingsTriggers(t, ctx, database, "enable", cutReadsLoadTriggers...)
	requireCorpusPostsCarried(t, database)
	fillTextVersionsPast(t, database, cut)
	asOfSyntheticFinish(t, database, "128MB", 0)
	recordEmbeddingProjectKeyFill(t, database, true)
	// explainSearchSamples requires two counted runs of one statement, in one transaction, to agree
	// on their plan, so no table's planner inputs may change while a statement is sampled.
	// Autovacuum can change them. A fixture write (cutReadsChangeEvery) whose own vacuum could not
	// mark every page all-visible, because another session held the horizon, is vacuumed again
	// later, during whichever statement is sampled then. The second run then plans with the new
	// relallvisible once the sampling backend reads the invalidation, as a backend does that falls
	// behind the shared invalidation queue other tests' clones fill. So no table of this private
	// database outside the system catalogs, nor its TOAST table, is autovacuumed or autoanalyzed, as
	// storetest's embeddingsStatistics turns them off for embeddings. Each fixture write vacuums and
	// analyzes what it wrote before the next count, and main's statement and the head's are counted
	// under the same inputs.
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
	// The meaning statements also read tables inherited from the template or written while
	// deriving the corpus. Settle their visibility maps after the last write, before counting
	// blocks: a later vacuum can otherwise remove an index-only scan's heap fetches.
	if _, err := database.Pool.Exec(ctx, "vacuum analyze"); err != nil {
		t.Fatalf("vacuum the corpus database: %v", err)
	}
}

// carryCorpusWindows copies the corpus's message windows to their comment twins as release 1's
// background copy does once the migrations have run (docs.CopyMovedEmbeddings), from its first row:
// each twin is appended after every window the load wrote, as a deployment's copy appends it, so
// the windows of every other kind keep the pages the load gave them, and the copies triggers write
// each twin's copy into moved_comment_vectors.
func carryCorpusWindows(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `update embeddings_copy set cursor = null, ended = false, done = false`); err != nil {
		t.Fatalf("start the copy of the corpus's message windows from its first row: %v", err)
	}
	for run := 0; ; run++ {
		done, err := docs.CopyMovedEmbeddings(t.Context(), database.Pool)
		if err != nil {
			t.Fatalf("copy the corpus's message windows: %v", err)
		}
		if done {
			return
		}
		if run == 100 {
			t.Fatalf("the copy of the corpus's message windows is not done after %d runs", run+1)
		}
	}
}

// requireCorpusPostsCarried fails the test unless the corpus's messages are moved posts as a base
// write leaves them once release 1 serves: each message the comment of its id marked moved (the
// derivation keeps the messages' mirror on, asof_corpus_derive.test.sql), and each embedded window
// of a standing message of an issue a copy in moved_comment_vectors, which the copy of the windows
// writes (carryCorpusWindows, or the embeddings mirror where a build's load runs it). A corpus they
// did not carry would leave the moved posts' arm nothing to find, while main's message arm, which
// reads the message side, finds them.
func requireCorpusPostsCarried(t *testing.T, database *store.Store) {
	t.Helper()
	var messages, uncarried, windows, uncopied int
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from public.messages),
		       (select count(*) from public.messages m
		         where not exists (select from public.comments c where c.id = m.id and c.moved)),
		       count(*),
		       count(*) filter (where not exists (
		         select from public.moved_comment_vectors v where v.id = 'comment/' || substr(e.id, 9)))
		  from public.embeddings e
		  join public.messages m on m.id = split_part(substr(e.id, 9), '#', 1)::uuid
		 where e.kind = 'message_block' and e.embedding is not null and m.issue_key is not null and m.deleted_at is null`).
		Scan(&messages, &uncarried, &windows, &uncopied); err != nil {
		t.Fatalf("read whether the corpus's messages are carried: %v", err)
	}
	if messages == 0 || uncarried != 0 || windows == 0 || uncopied != 0 {
		t.Fatalf("the corpus holds %d messages, %d of them with no moved comment, and %d embedded windows of standing messages of an issue, %d of them with no copy: want every message carried and every such window copied",
			messages, uncarried, windows, uncopied)
	}
}

// cutReadsLoadTriggers is the triggers on embeddings that buildCutReadsCorpus's writes of its
// windows would fire and that it turns off for those writes and on again after
// (setEmbeddingsTriggers):
//   - meaning_vectors_insert, meaning_vectors_update and meaning_vectors_clear (migration
//     20261212052521) copy a window into meaning_vectors. meaning_vectors_sync plans its statements
//     again for each row it is called for, so with them on the copy of the corpus's windows is most
//     of its build. No statement these tests measure reads meaning_vectors: a search at a cut walks
//     embeddings (searchAsOfWindows), and the copy serves the search of the present alone, and they
//     write no row of embeddings.
//   - embeddings_mirror (migration 20261221163134) writes each message window's comment twin in
//     the load's own statement, which would lay each twin on the page beside its message window.
//     A deployment's twins come from the copy that runs after the migrations, appended after every
//     window, so the build carries them that way (carryCorpusWindows), and the windows of the
//     other kinds keep the pages they have without twins, which the walk bounds were measured on.
//
// Every write after the build, a test's own, fires them as production does.
var cutReadsLoadTriggers = []string{"meaning_vectors_insert", "meaning_vectors_update", "meaning_vectors_clear", "embeddings_mirror"}

// cutReadsTableStates is, for the test's log, each table whose size and statistics decide the
// cut's plan (a hash join over one sequential read of issues, or a probe of issues_pkey for each
// window): its pages as the planner reads them and on disk, its rows as the planner reads them,
// live and dead, its updates and how many were HOT, and its vacuums and analyzes, by hand and by
// autovacuum; then each other session of the database that holds back the horizon a vacuum cleans
// to. A plan the bound refuses on one machine and not on another differs in one of these.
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

// cutReadsWindowCounts is how many windows of each kind project holds, for the test's log.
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

// searchStatementSent sends GET target as alice and answers the one statement, of those recorded
// from before it, that match holds of (what names such statements in a failure): at the present
// as the pool sends it and at a cut as the store binds it (asof.Bind). The query mode the store
// puts in front of a bound statement's arguments (store's boundArgs) is no argument of the
// statement, and is left out. It fails the test unless the search answers 200, names cut in
// Dispatch-As-Of where cut is not empty and none where it is, and check finds no problem in its
// answer (check answers the problem, or "" for none).
func searchStatementSent(t *testing.T, statements *statementCounter, handler http.Handler, target, cut, what string,
	match func(sql string) bool, check func(answer displaymodel.SearchResponse) string) explaintest.Statement {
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
	args := slices.DeleteFunc(slices.Clone(matched[0].args), func(argument any) bool {
		_, mode := argument.(pgx.QueryExecMode)
		return mode
	})
	return explaintest.Statement{SQL: matched[0].sql, Args: args}
}

// cutReadsMeaningStatement is the one meaning statement the search of GET target at cut sent
// (searchStatementSent), which cutMeaningStatementMarker identifies. It fails the test unless the
// search answers undegraded, with results.
func cutReadsMeaningStatement(t *testing.T, statements *statementCounter, handler http.Handler, target string, cut asof.Cut) explaintest.Statement {
	t.Helper()
	return searchStatementSent(t, statements, handler, withAsOf(t, target, cut), cut.String(), "meaning statements",
		func(sql string) bool { return strings.Contains(sql, cutMeaningStatementMarker) },
		cutRoutedPageCheck(0))
}

// cutReadsArm is what one meaning arm's subtree read: the shared buffers it hit and read, the
// rows its root answered, the buffers of its walk (the scan of embeddings and the nodes under it),
// the windows its test checked at a cut (the rows the walk handed up to it, searchAsOfWindows'
// level e), how many times it read an issue as it stood at the cut (issueReads), the issue arm's
// own version reads (versionReads, physical scans of cutReadsVersionTables' relation, a bitmap heap
// scan and its index children counted once; cutReadsArmBlocks), for the ask arm the rows its item
// map read from its posts' table (cutReadsPostTables), which are the posts the map tests
// (searchAsOfPostWindows), and the reads of a row as it stood at the cut in that map's plan:
// an issue's (mapIssueReads), counted as issueReads counts them, and the reads of events
// (mapEventReads), which in the map only a shadow makes, an issue's or a post's. For the test's log
// it holds the buffers each kind of node of the arm read itself (its own less its children's)
// with how often it ran, the most first. It also holds the blocks of the catalogs each counted run
// of its measurement read, in run order (catalogReads, explainSearchSamples), the same for every
// arm of one measurement, which a failure that compares two counts prints: anything but zeros
// there means a reset of the backend's caches reached a counted run.
type cutReadsArm struct {
	blocks, rows                 float64
	walk, checked                float64
	issueReads, versionReads     float64
	postRows                     float64
	mapIssueReads, mapEventReads float64
	reads                        string
	catalogReads                 []int64
}

// cutReadsPostTables is the table of the posts the item map of the ask arm reads
// (searchAsOfPostWindows), by the arm's window kind. The map's plan is the one named
// cutReadsItemMap, and each row its own scan of that table hands up, the one in the map's plan and
// in no subplan of it, is a post the map tests, since the map's project test is a filter of that
// scan (searchAsOfAsksOfProject). No other read of the table counts: a read in a subplan of the
// map, such as a shadow's for a filter a search sets or for the document of an ask of no issue, and
// a read outside the map, such as the ask arm's read of a window's ask whose issue does not exist
// at the cut (searchAsOfAskWindowProject).
var cutReadsPostTables = map[string]string{"ask_part": "asks"}

// cutReadsVersionTables is the version relation counted for the issue meaning arm, by window kind.
// It counts its search_text_versions probe alone, not the primary document's artifacts and
// artifact_versions probes: those depend on the same filtered issue, but are separate reads, not
// additional reads of the issue's version. The ask arm's version reads are not counted.
var cutReadsVersionTables = map[string]string{"issue": "search_text_versions"}

// cutReadsItemMap is the name a plan gives the plan of the item map of the ask arm, the
// MATERIALIZED member item_tests of its walk (searchAsOfPostWindows).
const cutReadsItemMap = "CTE item_tests"

// perWindow is the blocks the arm read beyond its walk for each window its test checked.
func (a cutReadsArm) perWindow() float64 {
	if a.checked == 0 {
		return 0
	}
	return (a.blocks - a.walk) / a.checked
}

// problems is how the arm of kind broke its test's bounds at the cut, one phrase each that names
// the arm and both numbers, or none: windows checked other than want, the count its corpus sets
// (cutReadsChecked); a walk of more than walkBound blocks; and more
// than perWindowBound blocks beyond its walk for each window checked (perWindow).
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

// cutReadsWalkLevel matches the alias of the level of searchAsOfWindows that hands each window up
// to its test, as a plan names it (e, or e_<n> where the statement holds several).
var cutReadsWalkLevel = regexp.MustCompile(`^e(_[0-9]+)?$`)

// explainSearch runs statement as EXPLAIN (options, FORMAT JSON) runs times, as
// explainSearchSamples runs it with runs-1 warm-up runs and one counted run, and answers the
// counted run's plan. what names the statement in a failure. A caller that counts shared buffers
// names BUFFERS in options and runs it twice: the first run warms the buffers and the backend's
// caches and takes the statement's locks, and the second counts behind explainSearchSamples'
// fence.
func explainSearch(t *testing.T, database *store.Store, statement explaintest.Statement, scan []string, options, what string, runs int) json.RawMessage {
	t.Helper()
	plan, _ := explainSearchSamples(t, database, statement, scan, options, what, runs-1, 1)
	return plan
}

// explainSearchStatement is the name explainSearchSamples prepares the statement it measures
// under, on the connection it holds for one measurement.
const explainSearchStatement = "explain_search_statement"

// explainOneBlockReads is the setting under which explainSearchSamples counts shared buffers: each
// read of a read stream reads one block, so that every block a counted run reads is counted
// (explainSearchSamples says why).
const explainOneBlockReads = "set local io_combine_limit = 1"

// explainSearchSamples runs statement as EXPLAIN (options, FORMAT JSON) in one transaction of its
// own, under the settings of scan (searchScanSettings) with jit off (asOfJITOff says why):
// warmups runs, whose plans it does not decode, then countedRuns counted runs. It answers the
// whole plan of the counted run whose root hit and read the fewest shared buffers, first on a
// tie, and, where options count shared buffers (explainCountsBuffers), the blocks of the catalogs
// each counted run read, in run order, which it also logs. Multiple counted runs must agree on
// their ordered nodes' plan and row work (countSpeedStatement), apart from buffer counts and
// HeapFetches, which depends on the visibility map; so that they are planned from the same
// statistics, the transaction first holds the tables still (explainHoldPlannerInputs). A sole
// counted run needs no node walk. what names the statement in a failure.
//
// It prepares statement in the transaction, under the types Postgres gives its parameters, on a
// connection it holds for the measurement, writes each argument as a literal of its type
// (statementLiterals), and sends every run as an EXPLAIN EXECUTE of the prepared statement, all
// of them in one simple-protocol message; the settings and the hold go before it as commands of
// their own. force_custom_plan plans each run from the arguments' values, as an EXPLAIN of the
// statement's text with its arguments bound plans it, however many runs there are. A prepared
// statement belongs to the connection and outlives a rollback, so it is deallocated on the same
// connection after the rollback, a failed measurement's too: pgx's Deallocate sends a protocol
// Close, which drops a statement PREPARE made and is no error where none was made.
//
// Where options count shared buffers, the message fences the counted runs from a reset of the
// backend's caches. Postgres keeps one queue of 4,096 catalog-change messages for every database
// on the server and resets a backend that falls that far behind it (SICleanupQueue, sinvaladt.c).
// The backend takes the reset at its next AcceptInvalidationMessages (ReceiveSharedInvalidMessages,
// sinval.c): it drops its catalog caches and builds again, at once, every relcache entry the
// statement holds open (RelationCacheInvalidate, relcache.c). EXPLAIN counts the catalog reads of
// that rebuild, and of each cache miss after it, in whichever plan node runs then: 3 blocks in a
// Sort's own count (its sort-support lookup, tuplesort_begin_heap), hundreds in a node that
// detoasts. A backend accepts invalidations when it reads from the client with a catch-up signal
// pending (ProcessClientReadInterrupt, postgres.c), which it does not do inside one message; at
// the parse of a statement that names a relation (relation_openrv_extended, relation.c), which the
// message's reads of the catalog blocks do not do but EXPLAIN EXECUTE does whenever the statement
// calls an SQL function whose body is stored as text and names a table: the planner parses the body
// each time it plans the statement, when it tries to inline the call (inline_function, clauses.c),
// and the executor parses it again whenever its cached plan of the function is invalidated
// (functions.c), which is why session_clause_visible and session_content_visible, which the
// search statements call, have stored bodies (migration 20261212064519); and at each lock the
// transaction does not already hold (LockRelationOid, lmgr.c). The warm-up takes the locks of the
// statement's plan, held to the end of the transaction, but a detoast opens a TOAST table and its
// index and closes both, giving the locks back (toast_fetch_datum, detoast.c;
// heap_fetch_toast_slice, heaptoast.c), so each detoast takes them again, and LOCK TABLE refuses a
// TOAST relation (RangeVarCallbackForLockTable, lockcmds.c). So the message first reads each
// TOAST table of the database through its index (explainFence): the parser locks each TOAST table
// and the planner each of its indexes, both to the end of the transaction, so a detoast in a
// counted run takes no lock. The message then answers each of those relations the backend holds
// no lock on, and the measurement fails naming them before it reads a count; that read names
// relations, so it comes before the warm-up, never between it and the last counted run. The
// message reads the blocks the transaction has read from the catalogs once before the warm-up,
// so that what such a read looks up is in the backend's caches, then before the first counted run
// and after each, a read that reads no block itself: the blocks a counted run read from the
// catalogs are the difference of the reads on either side of it, and while the fence keeps a
// detoast from taking a reset, a run that parses such an SQL function's body can still take one,
// which those reads show. The fence does not cover a reset taken during the warm-up, which takes
// the statement's locks for the first time: the first counted run, and sometimes the second, then
// reads back the catalog entries that reset dropped, mostly in its planning but a few blocks in its
// plan, and those reads show that too.
//
// Where options count shared buffers, every read of a read stream in the transaction is also one
// block (explainOneBlockReads), so that each block a counted run reads is counted. A sequential or
// bitmap heap scan reads its table through a read stream, which joins up to io_combine_limit
// neighbouring blocks into one read (read_stream.c). Each block such a read takes is pinned at
// once, and counted at once if it is a hit; a miss is counted when its read starts. Under an
// io_method other than sync, as the tests' servers run, a read that finds another backend reading
// one of its blocks stops short of that block (AsyncReadBuffers, bufmgr.c), and hands it and the
// blocks after it, still pinned, to the next read. When that other backend has made the block
// valid by then, the next read takes it as a hit without counting it, in neither the plan node's
// hits nor its reads (StartReadBuffersImpl, bufmgr.c, at PostgreSQL 18.7 and at master). So a
// scan can count fewer blocks than it read when another backend reads the same blocks of the same
// table from outside shared buffers at the same moment: on the tests' shared server, a search of
// the same database that runs beside the measurement, while other tests push its pages out of the
// 128 MB of shared buffers. The walk of a meaning arm is such a scan, a bitmap heap scan of
// embeddings, and two readings of one statement then differed there by a few blocks (INFRA-8556).
// With io_combine_limit at 1 every read is one block, which no read stops short of and none hands
// on: each block is counted when it is pinned or when its read starts, or, if another backend read
// it first, when this read finds it valid (AsyncReadBuffers). A scan that runs to its end, as each
// walk does into its sort, pins the same blocks as before, and the planner does not read the
// setting.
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
	// Each answer the measurement reads is found by its place in the message: the lock check's,
	// each counted run's, and, in a fenced message, each read of the catalog blocks around the
	// counted runs, one before the first and one after each, so that run k read reads[k+1] less
	// reads[k].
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

// explainCountsBuffers is whether options, the EXPLAIN options a caller of explainSearchSamples
// names, ask for shared buffer counts: whether one of them is BUFFERS, other than BUFFERS OFF,
// FALSE or 0. A caller that leaves BUFFERS out reads a plan or a row count, which no reset moves,
// though EXPLAIN ANALYZE on PostgreSQL 18 reports buffers unasked.
func explainCountsBuffers(options string) bool {
	for option := range strings.SplitSeq(options, ",") {
		if words := strings.Fields(strings.ToLower(option)); len(words) > 0 && words[0] == "buffers" {
			return len(words) == 1 || !slices.Contains([]string{"off", "false", "0"}, words[1])
		}
	}
	return false
}

// explainFence is the statements the message of explainSearchSamples sends around counted runs
// that count shared buffers: lock reads every TOAST table of the database's own tables through its
// index, so the transaction holds AccessShareLock on each and on each of its indexes to its end;
// check answers each of those relations this backend holds no granted AccessShareLock on; and
// catalogBlocks answers the blocks the transaction has read so far from every catalog relation,
// whose OIDs it takes as an array literal, so that it names no relation.
type explainFence struct {
	lock, check, catalogBlocks string
}

// explainOwnTables is the pg_class c filter for the database's own tables, none of them temporary.
const explainOwnTables = `c.relkind = 'r' and c.relpersistence <> 't'
		   and c.relnamespace not in ('pg_catalog'::regnamespace, 'information_schema'::regnamespace, 'pg_toast'::regnamespace)`

// newExplainFence writes explainFence's statements from what tx reads of the catalog: the TOAST
// table of each of the database's own tables (explainOwnTables: none in pg_catalog,
// information_schema or pg_toast, nor a temporary table, whose TOAST table only its own session
// reads), every index of each, and the OIDs of the catalog relations, every pg_class row below
// 16384, the first OID of an object made after initdb: the catalogs with their indexes and TOAST
// tables, and initdb's few other relations, such as information_schema's, which no counted run
// reads.
//
// It reads first whether the role may name a TOAST table, which takes USAGE on schema pg_toast
// (has_schema_privilege), and where it may not it fails the test with a message of its own, before
// lock could fail on the name with `permission denied for schema pg_toast` (SQLSTATE 42501).
// legion-testpg's start grants the pods' test role that USAGE in template1, which storetest's
// databases are made from; CI's login is a superuser. Reading a TOAST table also takes owning its
// table, which the role does for every table its migrations make. It fails where the database
// holds no TOAST table, since lock would then lock nothing.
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

// explainMessageValue is the one value of result, a statement's answer in the message
// explainSearchSamples sends, failing the test unless the answer is one row of one value.
func explainMessageValue(t *testing.T, result *pgconn.Result, what string) []byte {
	t.Helper()
	if len(result.Rows) != 1 || len(result.Rows[0]) != 1 {
		t.Fatalf("a statement of the message the %s is explained in answered %d rows, want one row of one value", what, len(result.Rows))
	}
	return result.Rows[0][0]
}

// explainCatalogBlocks is the blocks of the catalogs the transaction has read so far, as result,
// the answer of explainFence's catalogBlocks in the message of explainSearchSamples, gives them.
func explainCatalogBlocks(t *testing.T, result *pgconn.Result, what string) int64 {
	t.Helper()
	blocks, err := strconv.ParseInt(string(explainMessageValue(t, result, what)), 10, 64)
	if err != nil {
		t.Fatalf("read the blocks of the catalogs around a counted run of the %s: %v", what, err)
	}
	return blocks
}

// explainHoldPlannerInputs takes SHARE UPDATE EXCLUSIVE, in tx and until it ends, on every table
// of the database's own schemas that tx's role may update, so that no VACUUM or ANALYZE changes
// what the planner reads between the runs explainSearchSamples compares.
//
// Each EXPLAIN plans its statement again, from the table's pg_class row and statistics as the
// backend holds them: an index-only scan is costed by the share of the table's pages a VACUUM
// last found all-visible (relallvisible, estimate_rel_size, plancat.c), and every other path by
// the row counts and statistics an ANALYZE last wrote. An autovacuum worker that vacuums or
// analyzes a table of the statement while the runs go on changes those inputs, and the next run
// can take another plan (a sequential scan of search_text_versions becomes an index-only scan of
// its search_text_versions_item_start once its pages are all-visible), which the agreement check
// then fails. Autovacuum takes SHARE UPDATE EXCLUSIVE on the table it works on, and an
// autovacuum that is not for wraparound skips a table it cannot lock at once (VACOPT_SKIP_LOCKED,
// table_recheck_autovac, autovacuum.c), where one for wraparound waits for the lock as a VACUUM,
// ANALYZE or CREATE INDEX of another session does, until tx ends. Rows are read and
// written as before, since ROW EXCLUSIVE does not conflict with the lock. The locks come before
// the first run, and taking each reads the invalidation messages already sent, so a VACUUM that
// ended just before is read by every run alike. A table that the role may not update stays
// unlocked: LOCK refuses it, and it is no table of the Dispatch schema the statements read. The
// lock leaves what is measured as each caller prepared it, its own VACUUM or ANALYZE included.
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

// planWorkDifferences names each node at which two counted runs' plan or row work differ, by its
// place in the walk, with every field of both nodes in Go syntax: Node.String names only the scan,
// which hides the loops, rows, conditions and removed-row counts the comparison also reads.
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

// cutReadsArmBlocks runs statement as EXPLAIN (ANALYZE, BUFFERS, TIMING OFF, FORMAT JSON) under
// the meaning scan's settings in one transaction: one warm-up run and two counted runs
// (explainSearchSamples), behind the fence explainSearchSamples puts around counted runs that
// count shared buffers. The fence makes the transaction hold a lock on each TOAST table and its
// index to its end, so a detoast in a counted run takes no fresh lock, which would let a reset of
// the backend's catalog caches land in that run. The counted runs also read each block of a read
// stream on its own (explainOneBlockReads), so that a walk's bitmap heap scan counts each block it
// reads even where another backend reads the same blocks at the same moment. It answers each
// meaning arm by its window kind (meaningArms), with every field and the reads by scan taken from
// the one counted run whose root read the fewest shared buffers, first on a tie, and with the
// blocks of the catalogs each counted run read (cutReadsArm.catalogReads): anything but zeros
// there means a reset reached a counted run all the same, as one still can where a run parses an
// SQL function's text body (explainSearchSamples says where). The second counted run is there for
// the check that both runs agree on their plan and row work. Nothing here reads a node's time, so
// the runs leave out EXPLAIN's clock reads around each row of each node (TIMING OFF): ANALYZE
// still counts each node's rows, loops and buffers, the figures every caller reads.
//
// An arm's issue reads are the loops of its scans of the issues table whose alias is not
// present_issue's: the issues shadow's, which the ask arm reads after its walk for
// each distinct issue that changed after the cut (searchAsOfKeptIssues), and the status at the cut
// (searchAsOfIssueStatus), which a search that narrows by no status does not run. Every present
// read of an issue is aliased present_issue: the issue arm's test, each project filter
// (searchAsOfIssueProject, searchAsOfProjectIssues), the read of the kept windows' issues and the
// ask arm's test that a window's issue exists at the cut (asof.IssueAtCut). A node
// that never ran has no loops, and so counts none. The issue arm's version reads are the loops of
// physical scans of cutReadsVersionTables' relation (tree.physicalScanOf): a bitmap heap scan and
// its index children count once. It counts its version lateral's search_text_versions scans;
// its primary-document probes are not reads of its own version and do not count. Arms absent
// from cutReadsVersionTables count no version reads. The reads of the ask arm's item map are those
// of the nodes under the plan named cutReadsItemMap in the arm (cutReadsArm).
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
		// Sum scan subtrees once: a correlated second read is already in its parent scan's
		// buffers, and a bitmap heap scan includes its index children.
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

// cutReadsArmOf is the arm of kind in arms, failing the test unless its blocks, walk blocks and
// windows checked are nonzero.
func cutReadsArmOf(t *testing.T, arms map[string]cutReadsArm, kind string) cutReadsArm {
	t.Helper()
	arm := arms[searchMeaningArmKinds[kind]]
	if arm.blocks == 0 || arm.walk == 0 || arm.checked == 0 {
		t.Fatalf("at the cut the %s arm reads %.0f blocks, its walk reads %.0f blocks and its test checks %.0f windows: an arm the plan lacks says nothing of its reads", kind, arm.blocks, arm.walk, arm.checked)
	}
	return arm
}

// cutReadsByScan is the buffers each kind of node of nodes, a subtree of tree, read itself: its
// buffers less its children's, summed over every node of that type and relation or index, with
// how often those nodes ran, one line each, the most first.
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
