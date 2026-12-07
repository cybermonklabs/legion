// search_as_of_reads_test.go holds what each meaning arm of a search at a past time reads: the
// shared buffers each arm's plan hit and read, against the windows its corpus sets for its test to
// check, the blocks its walk may read and what the arm may read beyond its walk for each window its
// test checks, on a corpus the test makes up with the synthetic corpus's builder
// (as_of_meaning_cost_test.go). It also holds each arm's walk at a cut to main's by the rules of the
// walk's acceptance (cutWalkRules): the windows it keeps, and every stage after them, on a fixture
// whose tied, positive vectors give real responses.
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
	"net/http/httptest"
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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// cutReadsCounts is the corpus TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent reads, in
// the shape of production's: two projects, with windows of every kind the meaning arms read
// spread over their items, and the project searched holding more windows of each kind than the
// arm takes (contracts.SearchKindDepth issue windows, searchWindowCandidates of each other kind),
// as INFRA did (7,597 issue windows, 13,406 ask windows and 43,297 message windows, which the
// present's arms read whole, and the comment and document windows production walks through
// embeddings_cosine). The other project's windows lie among them at every distance, so a walk that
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

// cutReadsBound is how many times the shared buffers of a read at the present the same read at
// the cut may take, where a test holds the one to the other:
// TestAPhraseSearchAtACutReadsItsKeywordLegsWithinTheBoundOfThePresent holds keyword legs to it,
// and TestASearchAtACutReadsWithinThePresentBoundWhenNearestItemsFail holds whole meaning arms.
const cutReadsBound = 1.5

// cutReadsPerWindow is the blocks each meaning arm at the cut may read beyond its walk (everything
// but the scan of embeddings) for each window its test checks. The bound is the arm's own reads
// and not a ratio with the same arm at the present, whose blocks measure its plan and the corpus.
// Each present arm tests the visibility in graph_nodes of each window or post it reads before its
// limit (the issue arm 1,136 times, the document arm 2,161, the comment arm 2,076, the ask arm 600
// and the message arm 950), by a sequential scan of graph_nodes, 4 blocks, or by one probe of its
// primary key, 1 block, as the table's statistics decide. The present ask and message arms read
// the project's asks, messages and issues whole through a join, a fraction of a block a window on
// this corpus, and on production's every window of INFRA, 13 and 43 times as many windows as the
// arm takes; this corpus cannot hold that shape at a size this test can build.
//
// When the figures below were measured, each window the test checks read its node's visibility in
// graph_nodes, 4 blocks by the sequential scan and 1 by a probe. Each arm now tests its windows
// against one read of its kind's hidden nodes through graph_nodes_hidden (searchAsOfVisibleItem),
// and reads no block of graph_nodes for each window. Beside that, in blocks a window: an issue
// window reads the issue's present row (issues_pkey, 3), its primary document
// (artifacts_one_primary, 3) and that document's newest version number (artifact_versions, 3), and
// its version at the cut (search_text_versions_item_start, 3, and 2 more of that index); a
// document window, the document through the artifacts shadow (artifacts_pkey, 3, and its renames
// after the cut through events_created_at, 2), its newest artifact_versions row (3) and its issue's
// present row (issues_pkey, about 3); a comment window, the comment's present row (comments_pkey,
// 3), its version at the cut (search_text_versions_pkey, 3; searchAsOfVersionThen), its issue's
// present row (3) and its test of a change (asof.CommentUnchangedAfter: events_comment_state, 2,
// and the events heap, 1); an ask window, the same of the ask, with events_ask_state, 2, and the
// events heap, about 1.3 (asof.AskUnchangedAfter); and a message window, the same of the message
// (messages_pkey, issues_pkey, search_text_versions_pkey, events_message_state and the events
// heap; asof.MessageUnchangedAfter).
//
// Measured on this corpus in a run under each plan: 18.04 blocks a window for the issue arm,
// 14.86 for the document arm, 16.01 for the comment arm, 16.34 for the ask arm and 16.00 for the
// message arm with graph_nodes read by sequential scans, and about 3 fewer in each arm with it read by
// probes: 15.16, 11.86, 13.01, 13.34 and 13.00. Each bound is the arm's larger measure with at
// most 20% on it.
//
// A figure for each window checked, beyond the walk, does not see a regression that only adds
// windows checked, each read as before, or only adds blocks to the walk: neither moves it. So the
// test also holds each arm's windows checked to the count its corpus sets (cutReadsChecked) and
// its walk to cutReadsWalk, all three in cutReadsArm.problems.
var cutReadsPerWindow = map[string]float64{"issue": 21.6, "document": 17.8, "comment": 19.2, "ask": 19.5, "message": 18}

// cutReadsWalk is the blocks each meaning arm's walk at the cut may read, its scan of embeddings
// (cutReadsArm.walk), which cutReadsPerWindow leaves out. Each walk reads every window of the
// arm's kind that the project searched holds, by a Bitmap Heap Scan of embeddings, and sorts
// them, about 3.1 blocks a window: the corpus sets the walk. The ask and message walks also test
// the reader's sight of each window's item before they read its distance (searchAsOfPostWindows),
// through one hashed read of the item kind's nodes that searchAsOfVisibleItem holds: an Index Scan
// of graph_nodes_hidden, under the walk's Bitmap Heap Scan of embeddings, 2 blocks on this corpus,
// whose graph_nodes holds no node that index holds. The rest of each of those two walks reads what
// main's reads, block for block. No plan of graph_nodes moves the other walks.
//
// Measured on this corpus, the same in each of 30 runs under each plan of graph_nodes in builds
// Jobs on PostgreSQL 18.7: 3,481 blocks for the issue arm, 6,674 for the document arm, 6,403 for
// the comment arm, 3,797 for the ask arm and 3,975 for the message arm; and 3,481, 6,674, 6,413,
// 3,798 and 3,979 in CI's envoy-go-race-api on PostgreSQL 18.6, before the ask and message walks
// took their sight test. With it, the ask and message walks read 3,800 and 3,981 blocks, the same
// in each of 30 runs in builds Jobs on CI's own PostgreSQL 18.6 image, and the other three walks
// as before; the plans of those runs put the 2 more blocks in that Index Scan. Each bound is the
// arm's larger measure of the two servers, with nothing on it, since the walk did not move from
// run to run on either server: the bound is the smallest that holds every measured run. A change
// of the corpus, of the walk's plan or of the server that moves a walk changes it on purpose and
// must set the bound again from new runs, as a change of the window limit must set cutReadsChecked
// again.
var cutReadsWalk = map[string]float64{"issue": 3481, "document": 6674, "comment": 6413, "ask": 3800, "message": 3981}

// cutReadsChecked is the windows each meaning arm checks on the corpus of
// TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent, where every window of the project
// searched passes the arm's test, so the arm checks as many as the search's window limit keeps:
// contracts.SearchKindDepth for the issue arm, searchAsOfMeaningBody's $7, and
// searchWindowCandidates for every other arm, its searchWindowLimit. The project searched holds
// more windows of each kind than that: 1,136 issue, 2,161 document, 2,076 comment, 1,233 ask and
// 1,291 message windows. Measured the same in every run under both plans of graph_nodes.
//
// The counts are literals, and not read from those constants, on purpose: a change of the
// search's window limit changes these counts and the blocks each arm reads, and so fails the test
// until the change updates these counts, and the bounds beside them, on purpose. A raise of
// searchWindowCandidates to 2,000, for one, makes the document, comment, ask and message arms
// check 2,000, 2,000, 1,233 and 1,291 windows.
var cutReadsChecked = map[string]int{"issue": 100, "document": 1000, "comment": 1000, "ask": 1000, "message": 1000}

// cutReadsWindowStream is the second seed of the random stream the windows' vectors take, apart
// from the streams the corpus's items, events and windows take (asOfSyntheticWindowStream).
const cutReadsWindowStream = 3 << 32

// TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent holds each meaning arm of a search at a
// past time to checking as many windows as its corpus sets (cutReadsChecked), to a walk of at most
// cutReadsWalk blocks, and to reading at most cutReadsPerWindow blocks beyond its walk for each
// window its test checks (that map says why the bound is the arm's own reads, and why the windows
// checked and the walk have bounds of their own). The corpus is the synthetic corpus's
// (newAsOfSyntheticCorpus) at cutReadsCounts, its present tables derived from its event log and
// its keyword table filled as TestAsOfMeaningCostOnASyntheticCorpus builds it, with every window
// embedded before the cut, an hour after the corpus's newest event, so no item changed after the
// cut. Each window's vector is at a cosine of 0.3 to 0.95 with the query's (loadCutReadsWindows),
// so every window passes searchMeaningFloor and each arm joins its item for each window it keeps.
//
// It sends a search, of a word no text holds and narrowed to the project with the more issues,
// through the server at the cut alone, with the embeddings project_key fill recorded done, and
// records the meaning statement it sent, bound to the cut as the store sends it
// (cutReadsMeaningStatement): searchAsOfMeaningScopedQuery, the statement the read path picks at
// a cut for one project once the fill is done. It then runs that statement as EXPLAIN (ANALYZE,
// BUFFERS, FORMAT JSON) with the arguments it was sent with, under the meaning scan's settings,
// once to warm the buffers and once to count them, and reads each meaning arm of the kinds union
// (meaningArms) for the shared buffers its subtree and its walk hit and read and the windows its
// test checked. A block a node reads twice counts twice, and a hit counts as a read does, so the
// count is the plan's work and not the cache's state.
func TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	database.TextVersionsReachMargin = asOfReachMargin
	corpus := newAsOfSyntheticCorpus(t, cutReadsCounts.scaled(1))
	corpus.copyEvents(t, database)
	if derived, _ := deriveAsOfCorpus(t, database); !derived {
		t.Fatalf("derived no present table from corpus.events")
	}
	cut := asof.CutAt(time.UnixMicro(corpus.newest).Add(time.Hour))
	fillTextVersionsPast(t, database, cut)
	embedder := &fakeEmbedder{vectors: map[string][]float32{searchAtCutQuery: queryVector()}}
	dropAsOfSyntheticVectorIndexes(t, database)
	loadCutReadsWindows(t, database, corpus, embedder.Identity())
	asOfSyntheticFinish(t, database, "128MB", 0)
	for _, table := range []string{"events", "search_text_versions"} {
		if _, err := database.Pool.Exec(ctx, "vacuum analyze public."+table); err != nil {
			t.Fatalf("vacuum public.%s: %v", table, err)
		}
	}
	recordEmbeddingProjectKeyFill(t, database, true)

	var project string
	if err := database.Pool.QueryRow(ctx, `select project_key from public.issues group by 1 order by count(*) desc, 1 limit 1`).Scan(&project); err != nil {
		t.Fatalf("read the project with the more issues: %v", err)
	}
	t.Logf("the project searched, %s, holds these windows: %s", project, cutReadsWindowCounts(t, database, project))

	statements := &statementCounter{}
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, tracer: statements, embedder: embedder})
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
	for _, kind := range searchIndexedKinds {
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
	_ = writer.Flush()
	t.Logf("shared buffers hit and read by each meaning arm, the search of %s at the cut %s:\n%s", project, cut, table.String())
	if len(problems) > 0 {
		t.Errorf("at the cut %s", strings.Join(problems, "; "))
	}
}

// cutReadsSharedIssuesCounts is cutReadsCounts with few issues, so that each issue of the project
// searched holds many comment and document windows: the project searched holds 52 of the 80
// issues, with 1,741 comment windows and 1,794 document windows, about 34 of each kind for each
// issue, against about two at cutReadsCounts.
var cutReadsSharedIssuesCounts = func() asOfSyntheticCounts {
	counts := cutReadsCounts
	counts.issues, counts.issueWindows = 80, 80
	counts.issueCloses, counts.issueClaims, counts.issueReleases = 40, 20, 10
	return counts
}()

// cutReadsChangedIssuePerWindow is the blocks the comment and document arms at the cut may read
// beyond their walk for each window their test checks, on the corpus of
// TestASearchAtACutReadsEachChangedIssueOnceForAllItsWindows, where every issue changed after the
// cut. Each window the comment arm checks reads the comment's present row, its version at the
// cut, its test of a change (its state events) and its issue's present row; each window the
// document arm checks reads the document through the artifacts shadow (its row, and its renames
// after the cut), its newest artifact_versions row and its issue's present row, and no post. Each
// issue of those windows is read once from the issues shadow, about 10 blocks an issue (524 for
// the 52 issues each arm reads). When the figures below were measured, each window both arms
// checked also read its node's visibility in graph_nodes; each arm now reads its kind's hidden
// nodes once through graph_nodes_hidden (searchAsOfVisibleItem). Measured on this corpus in 30
// runs: 13.58 to 13.63 blocks a window for the comment arm and 12.54 to 12.59 for the document
// arm; and in each of 30 runs under each plan of graph_nodes, 13.57 and 12.54 with graph_nodes
// read by sequential scans, and 10.57 and 9.54 with it read by probes. Each bound is
// the arm's larger measure with at most 20% on it, as cutReadsPerWindow's are. The test also holds
// each arm's windows checked (cutReadsChangedIssueChecked) and its walk (cutReadsChangedIssueWalk),
// for the reason cutReadsPerWindow gives.
var cutReadsChangedIssuePerWindow = map[string]float64{"comment": 16.3, "document": 15.1}

// cutReadsChangedIssueWalk is the blocks the comment and document arms' walks at the cut may read
// on the corpus of TestASearchAtACutReadsEachChangedIssueOnceForAllItsWindows, as cutReadsWalk is
// on TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent's. Each walk reads every window of the
// arm's kind that the project searched holds, here by an Index Scan of embeddings using
// embeddings_vector_model, and sorts them, about 3.3 blocks a window: the corpus sets the walk, and
// no plan of graph_nodes moves it. Measured on this corpus, the same in each of 30 runs under each
// plan of graph_nodes in builds Jobs on PostgreSQL 18.7: 5,779 blocks for the comment arm and 5,938
// for the document arm; and 5,777 and 5,936 in CI's envoy-go-race-api on PostgreSQL 18.6. Each
// bound is the arm's larger measure of the two servers, with nothing on it, as cutReadsWalk's are.
var cutReadsChangedIssueWalk = map[string]float64{"comment": 5779, "document": 5938}

// cutReadsChangedIssueChecked is the windows the comment and document arms check on the corpus of
// TestASearchAtACutReadsEachChangedIssueOnceForAllItsWindows, where every window of the project
// searched passes the arm's test, so each arm checks as many as the search's window limit keeps,
// searchWindowCandidates through searchAsOfMeaningBody (searchWindowLimit). The project searched
// holds more windows of each kind than that: 1,741 comment and 1,794 document windows. Measured
// the same in every run under both plans of graph_nodes. The counts are literals, and not read
// from that constant, on purpose, as cutReadsChecked's are.
var cutReadsChangedIssueChecked = map[string]int{"comment": 1000, "document": 1000}

// TestASearchAtACutReadsEachChangedIssueOnceForAllItsWindows holds the document, comment, ask and
// message arms of a search at a past time, where every issue changed after the cut, to reading each
// issue as it stood at the cut once, and not once for each window of it the arm checks or for each
// post the arm's item map tests: each arm runs its issue read at most once for each issue of the
// project searched, and at least once. It holds the comment and document arms besides to checking
// as many windows as their corpus sets (cutReadsChangedIssueChecked), to walking at most
// cutReadsChangedIssueWalk blocks, and to reading at most cutReadsChangedIssuePerWindow blocks
// beyond their walk for each window their test checks; the ask and message arms have no such
// bounds. And it holds the item maps of the ask and message arms (searchAsOfPostWindows) to testing
// the posts of the project searched alone (cutReadsMapProblems), with a control of their own that
// puts each map back to every post of every project (cutReadsMapControl).
//
// On production most of these arms' windows belong to an issue whose updated_at is after the cut,
// so asof.IssueUnchangedAfter fails for it and each read of such an issue at the cut goes to the
// issues shadow, about 22 to 28 blocks; and the ask and message arms test every post of their
// scope in their map, before their walk, of which production holds 10,388 asks and 29,642 messages
// (asOfProductionCounts). The corpus is TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent's,
// built the same way, with few issues (cutReadsSharedIssuesCounts), and every issue's updated_at
// set after the cut, which sends each issue's read to the shadow (the shadow reads the events,
// none of which is after the cut, so the issue at the cut is its present row's and every answer is
// as before). The issue read is the scans of the issues table in the arm's plan other than its
// present rows' (present_issue; cutReadsArmBlocks). The corpus's two projects each hold asks and
// messages, which the test requires, so that a map of every project's posts reads more posts than
// the project searched holds.
//
// The bounds are the arm's own reads at the cut, as cutReadsPerWindow's and cutReadsWalk's are,
// and not a ratio with the same arm at the present, whose blocks move with its plan on this
// corpus.
func TestASearchAtACutReadsEachChangedIssueOnceForAllItsWindows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	database.TextVersionsReachMargin = asOfReachMargin
	corpus := newAsOfSyntheticCorpus(t, cutReadsSharedIssuesCounts.scaled(1))
	corpus.copyEvents(t, database)
	if derived, _ := deriveAsOfCorpus(t, database); !derived {
		t.Fatalf("derived no present table from corpus.events")
	}
	cut := asof.CutAt(time.UnixMicro(corpus.newest).Add(time.Hour))
	fillTextVersionsPast(t, database, cut)
	if _, err := database.Pool.Exec(ctx, `update public.issues set updated_at = $1`, cut.Time().Add(time.Minute)); err != nil {
		t.Fatalf("set every issue's updated_at after the cut: %v", err)
	}
	embedder := &fakeEmbedder{vectors: map[string][]float32{searchAtCutQuery: queryVector()}}
	dropAsOfSyntheticVectorIndexes(t, database)
	loadCutReadsWindows(t, database, corpus, embedder.Identity())
	asOfSyntheticFinish(t, database, "128MB", 0)
	for _, table := range []string{"events", "search_text_versions", "issues"} {
		if _, err := database.Pool.Exec(ctx, "vacuum analyze public."+table); err != nil {
			t.Fatalf("vacuum public.%s: %v", table, err)
		}
	}
	recordEmbeddingProjectKeyFill(t, database, true)

	var project string
	var issues int
	if err := database.Pool.QueryRow(ctx, `select project_key, count(*) from public.issues group by 1 order by count(*) desc, 1 limit 1`).Scan(&project, &issues); err != nil {
		t.Fatalf("read the project with the more issues: %v", err)
	}
	t.Logf("the project searched, %s, holds %d issues and these windows: %s", project, issues, cutReadsWindowCounts(t, database, project))
	t.Logf("the tables the cut's plan weighs, as the planner reads them: %s", cutReadsTableStates(t, database))

	statements := &statementCounter{}
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, tracer: statements, embedder: embedder})
	target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {project}}.Encode()
	statement := cutReadsMeaningStatement(t, statements, handler, target, cut)
	arms := cutReadsArmBlocks(t, database, statement)
	posts, others := cutReadsProjectPosts(t, database, project)
	for kind, count := range others {
		if count == 0 {
			t.Fatalf("the corpus holds no %s outside %s: a map of every project's posts would read no more than the project's, so no check of the %s arm's map could fail", kind, project, kind)
		}
	}
	for _, kind := range []string{"comment", "document", "ask", "message"} {
		arm := cutReadsArmOf(t, arms, kind)
		bound, bounded := cutReadsChangedIssuePerWindow[kind]
		walkBound, want := cutReadsChangedIssueWalk[kind], cutReadsChangedIssueChecked[kind]
		if bounded {
			t.Logf("at the cut the %s arm read %.0f blocks, %.0f of them in its walk, bound %v, for %.0f windows checked, of %d its corpus sets: %.2f blocks a window beyond its walk, bound %v; it read an issue as it stood then %.0f times, for the %d issues of %s; by scan:\n%s",
				kind, arm.blocks, arm.walk, walkBound, arm.checked, want, arm.perWindow(), bound, arm.issueReads, issues, project, arm.reads)
		} else {
			t.Logf("at the cut the %s arm read %.0f blocks, %.0f of them in its walk, for %.0f windows checked; its item map tested %.0f posts, of the %.0f %s holds; it read an issue as it stood then %.0f times, for the %d issues of %s; by scan:\n%s",
				kind, arm.blocks, arm.walk, arm.checked, arm.postRows, posts[kind], project, arm.issueReads, issues, project, arm.reads)
		}
		if arm.issueReads > float64(issues) {
			t.Errorf("at the cut the %s arm read an issue as it stood then %.0f times for the %.0f windows it checked, more than the %d issues of %s: it read the issue once for each window or each post",
				kind, arm.issueReads, arm.checked, issues, project)
		}
		if arm.issueReads == 0 {
			t.Errorf("at the cut the %s arm read no issue as it stood then for the %.0f windows it checked, though every issue of %s changed after the cut: it took each issue's present row",
				kind, arm.checked, project)
		}
		if bounded {
			for _, problem := range arm.problems(kind, want, walkBound, bound) {
				t.Errorf("at the cut %s", problem)
			}
		}
		if own, mapped := posts[kind]; mapped {
			for _, problem := range cutReadsMapProblems(kind, arm, own, project) {
				t.Errorf("at the cut %s", problem)
			}
		}
	}
	cutReadsMapControl(t, database, statement, posts, project)
}

// cutReadsProjectPosts is how many asks and how many messages project holds, by the arm that reads
// them ("ask", "message"), and how many every other project holds: an ask of an issue, and a
// message, is of its issue's project, and an ask of no issue of its document's. A message a
// delete marks is left out, as the message arm's map leaves it out.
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

// cutReadsMapProblems is how the item map of the ask or the message arm, of kind, broke its bound
// in a search of project, one phrase each, or none: it read no post (cutReadsArm.postRows), so the
// count found no scan of the posts' table, or it read more posts than own, the posts of that kind
// project holds (cutReadsProjectPosts), so it tested posts of other projects.
func cutReadsMapProblems(kind string, arm cutReadsArm, own float64, project string) []string {
	switch {
	case arm.postRows == 0:
		return []string{fmt.Sprintf("the %s arm's item map read no post of its kind: no scan of %s's table hands its posts up to its test",
			kind, kind)}
	case arm.postRows > own:
		return []string{fmt.Sprintf("the %s arm's item map tested %.0f posts, more than the %.0f of its kind %s holds: it tested the posts of other projects",
			kind, arm.postRows, own, project)}
	}
	return nil
}

// cutReadsMapControl plants the item maps of the ask and the message arms put back to every post
// of every project, on a copy of statement, the meaning statement of a search of project: each
// map's project test in the statement of one project (searchAsOfAsksOfProject,
// searchAsOfMessagesOfProject) made true. It runs the copy as cutReadsArmBlocks runs statement,
// which answers as statement does, since each walk reads the windows of project alone; and it
// fails the test unless cutReadsMapProblems finds each arm's map over its bound on the copy. own is
// the posts of each kind project holds (cutReadsProjectPosts).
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
			t.Errorf("the control put the %s arm's item map back to every post of every project, and its bound found nothing: the map tested %.0f posts, and %s holds %.0f",
				kind, arm.postRows, project, own[kind])
			continue
		}
		t.Logf("the control put the %s arm's item map back to every post of every project, and its bound found it: %s", kind, problems[0])
	}
}

// loadCutReadsWindows writes one row of embeddings for each window of corpus (windowKinds), as
// copyWindows writes the synthetic corpus's windows (asOfSyntheticCorpus.windowRow), but with a
// vector whose cosine with queryVector() is drawn from 0.3 to 0.95: its first component that
// cosine, and the rest a random direction of the length that makes it a unit vector.
func loadCutReadsWindows(t *testing.T, database *store.Store, corpus *asOfSyntheticCorpus, identity string) {
	t.Helper()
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
	if _, err := database.Pool.CopyFrom(t.Context(), pgx.Identifier{"public", "embeddings"}, asOfSyntheticWindowColumns, rows); err != nil {
		t.Fatalf("load the windows: %v", err)
	}
}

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
	match func(sql string) bool, check func(answer model.SearchResponse) string) explaintest.Statement {
	t.Helper()
	mark := statements.mark()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%.600s", target, response.Code, response.Body.String())
	}
	if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut {
		t.Fatalf("GET %s: %s is %q, want %q", target, contracts.DispatchAsOfHeader, named, cut)
	}
	if problem := check(decodeBody[model.SearchResponse](t, response)); problem != "" {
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
// (searchStatementSent): the one that holds meaning_comment_candidates, which only a meaning
// statement names. It fails the test unless the search answers undegraded, with results.
func cutReadsMeaningStatement(t *testing.T, statements *statementCounter, handler http.Handler, target string, cut asof.Cut) explaintest.Statement {
	t.Helper()
	return searchStatementSent(t, statements, handler, withAsOf(t, target, cut), cut.String(), "meaning statements",
		func(sql string) bool { return strings.Contains(sql, "meaning_comment_candidates") },
		func(answer model.SearchResponse) string {
			if answer.Degraded != "" || len(answer.Results) == 0 {
				return fmt.Sprintf("answered degraded %q with %d results: its meaning arms found nothing to read", answer.Degraded, len(answer.Results))
			}
			return ""
		})
}

// cutReadsArm is what one meaning arm's subtree read: the shared buffers it hit and read, the
// rows its root answered, the buffers of its walk (the scan of embeddings and the nodes under it),
// the windows its test checked at a cut (the rows the walk handed up to it, searchAsOfWindows'
// level e), how many times it read an issue as it stood at the cut (cutReadsArmBlocks), for the
// ask and message arms the rows their plan read from their posts' table (cutReadsPostTables),
// which are the posts their item map tests (searchAsOfPostWindows), and, for the test's log, the
// buffers each kind of node of the arm read itself (its own less its children's) with how often it
// ran, the most first.
type cutReadsArm struct {
	blocks, rows  float64
	walk, checked float64
	issueReads    float64
	postRows      float64
	reads         string
}

// cutReadsPostTables is the table of the posts the item map of the ask and the message arm reads
// (searchAsOfPostWindows), by the arm's window kind: each row a scan of it hands up is a post the
// map tests, since the map's project test is a filter of that scan (searchAsOfAsksOfProject,
// searchAsOfMessagesOfProject). Every other read of the table in the arm, a shadow's or the ask
// arm's read of a window's ask, runs only for a filter a search sets, for an ask of no issue, or
// for a window of an ask whose issue does not exist at the cut (searchAsOfAskWindowProject), and
// none runs in TestASearchAtACutReadsEachChangedIssueOnceForAllItsWindows.
var cutReadsPostTables = map[string]string{"ask_part": "asks", "message_block": "messages"}

// perWindow is the blocks the arm read beyond its walk for each window its test checked.
func (a cutReadsArm) perWindow() float64 {
	if a.checked == 0 {
		return 0
	}
	return (a.blocks - a.walk) / a.checked
}

// problems is how the arm of kind broke its test's bounds at the cut, one phrase each that names
// the arm and both numbers, or none: windows checked other than want, the count its corpus sets
// (cutReadsChecked, cutReadsChangedIssueChecked); a walk of more than walkBound blocks; and more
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

// explainSearchTwice is explainSearch run twice, the first run to warm the buffers and the second
// to count them, and answers the second run's plan.
func explainSearchTwice(t *testing.T, database *store.Store, statement explaintest.Statement, scan []string, options, what string) json.RawMessage {
	t.Helper()
	return explainSearch(t, database, statement, scan, options, what, 2)
}

// explainSearch runs statement as EXPLAIN (options, FORMAT JSON) runs times in one transaction of
// its own, under the settings of scan (searchScanSettings) with jit off (asOfJITOff says why), and
// answers the last run's plan. what names the statement in a failure.
func explainSearch(t *testing.T, database *store.Store, statement explaintest.Statement, scan []string, options, what string, runs int) json.RawMessage {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction the %s is explained in: %v", what, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, setting := range append(searchScanSettings(scan, time.Minute), "set local jit = off") {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	var raw []byte
	for range runs {
		if err := tx.QueryRow(ctx, "explain ("+options+", format json) "+statement.SQL, statement.Args...).Scan(&raw); err != nil {
			t.Fatalf("explain the %s: %v", what, err)
		}
	}
	return explaintest.OnePlan(t, raw)
}

// cutReadsArmBlocks runs statement as EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) under the meaning
// scan's settings (explainSearchTwice), and answers each meaning arm of the second run's plan by
// its window kind (meaningArms).
//
// An arm's issue reads are the loops of its scans of the issues table whose alias is not
// present_issue's: the issues shadow's, which every arm but the issue arm reads after its walk for
// each distinct issue that changed after the cut (searchAsOfKeptIssues), and the status at the cut
// (searchAsOfIssueStatus), which a search that narrows by no status does not run. Every present
// read of an issue is aliased present_issue: the issue arm's test, each project filter
// (searchAsOfIssueProject, searchAsOfProjectIssues), the read of the kept windows' issues and the
// ask and message arms' test that a window's issue exists at the cut (asof.IssueAtCut). A node
// that never ran has no loops, and so counts none.
func cutReadsArmBlocks(t *testing.T, database *store.Store, statement explaintest.Statement) map[string]cutReadsArm {
	t.Helper()
	plan := explainSearchTwice(t, database, statement, searchMeaningScan, "analyze, buffers", "meaning statement")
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
			reads: cutReadsByScan(tree, nodes)}
		posts, mapped := cutReadsPostTables[kind]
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
			if tree.relationOf(t, at, catalog) == "issues" && !strings.HasPrefix(node.Alias, "present_issue") {
				arm.issueReads += node.Loops
			}
			if mapped && tree.physicalScanOf(t, at, posts, catalog) {
				arm.postRows += node.Rows * node.Loops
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

// These tests are the window tests from main 0b8d586f, frozen independently of the query under
// test. The surrounding query builders are unchanged. Keep this oracle's tests, walk and issue
// reads separate: sharing the optimized test would make the equality check tautological.
func cutMainMeaningQuery(versions store.TextVersions, ranksFirst bool, scope meaningProjectScope) string {
	return searchQOpener(12) + searchAsOfVersions(versions, ranksFirst, searchMeaningSeenParam, 0) +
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
	statusThen := searchAsOfIssueStatus("present_issue", cut)
	document := cutMainKeptIssues("document", cut, `w.kept->>'issue_key' as issue_key, w.item as id, w.window_id, w.covers,
         w.kept->>'owner_project' as owner_project, w.kept->>'owner_slug' as owner_slug, w.kept->>'owner_name' as owner_name`,
		cutMainWindows("document_block", cut, windowOwnerUUID, scope,
			`jsonb_build_object('issue_key', a.issue_key, 'owner_project', p.key, 'owner_slug', a.slug, 'owner_name', a.name,
                   'created_at', v.created_at, `+cutMainPresentIssue+`)`, `
                from artifacts a
                left join public.issues present_issue on present_issue.key = a.issue_key
                join meaning_projects p on p.key = a.project_key
                join lateral (select v.number, v.created_at from public.artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1) v on true, q
               where a.id = `+windowOwnerUUID+` and a.kind = 'doc'
                 and v.created_at <= `+cut+`
                 and `+refs.VisibleKind("artifact", "a.ref_key", searchParam(seen))+
				project("p.key")+searchRowFilters(statusThen, "a.created_by", "v.created_at", searchSince), searchWindowLimit)) + `,
` + searchMeaningDocumentProjection
	commentThen := cutMainRowThen(false, "comments", "present_comment", "c", "id", asof.CommentUnchangedAfter("present_comment", cut),
		"id", "issue_key", "artifact_id", "author", "anchor", "edited_at", "created_at")
	comment := cutMainKeptIssues("comment", cut, `w.kept->>'issue_key' as issue_key, (w.kept->>'artifact_id')::uuid as artifact_id,
         w.kept->'anchor' as anchor, w.item as id, w.window_id, w.covers, w.kept->>'owner_project' as owner_project,
         w.kept->>'owner_slug' as owner_slug, w.kept->>'owner_name' as owner_name`,
		cutMainWindows("comment_block", cut, windowItemUUID, scope,
			`jsonb_build_object('issue_key', c.issue_key, 'artifact_id', c.artifact_id, 'anchor', c.anchor, 'owner_project', p.key,
                   'owner_slug', a.slug, 'owner_name', a.name, 'created_at', c.created_at, `+cutMainPresentIssue+`)`, `
                from public.comments present_comment`+commentThen+`
                join `+searchAsOfVersionThen("comment", "c", cut)+` on true
                left join public.issues present_issue on present_issue.key = c.issue_key
                left join artifacts a on a.id = c.artifact_id
                left join meaning_projects p on p.key = a.project_key, q
               where present_comment.id = `+windowItemUUID+`
                 and present_comment.deleted_at is null and v.body = present_comment.body
                 and `+refs.VisibleKind("comment", "c.id::text", searchParam(seen))+
				project("coalesce(present_issue.project_key, p.key)")+
				searchRowFilters(statusThen, "c.author", "coalesce(c.edited_at, c.created_at)", searchSince), searchWindowLimit)) + `,
` + searchMeaningCommentJoinedProjection + ",\n"
	askThen := cutMainRowThen(false, "asks", "present_ask", "k", "id", asof.AskUnchangedAfter("present_ask", cut),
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
	messageThen := cutMainRowThen(false, "messages", "present_message", "m", "id", asof.MessageUnchangedAfter("present_message", cut),
		"id", "issue_key", "author", "edited_at", "created_at")
	message := `meaning_message_candidates as (
  select w.kept->>'issue_key' as issue_key, w.item as id, w.window_id, w.covers, w.kept->>'issue_title' as issue_title,
         w.kept->>'issue_status' as issue_status, (w.kept->>'updated_at')::timestamptz as updated_at, w.distance
    from ` + cutMainWindows("message_block", cut, windowItemUUID, scope,
		`jsonb_build_object('issue_key', m.issue_key, 'issue_title', i.title, 'issue_status', i.status, 'updated_at', i.updated_at)`, `
                from public.messages present_message`+messageThen+`
                join `+searchAsOfVersionThen("message", "m", cut)+` on true
                join public.issues present_issue on present_issue.key = m.issue_key`+issueThen(false)+`, q
               where present_message.id = `+windowItemUUID+`
                 and present_message.deleted_at is null and v.body = present_message.body
                 and `+refs.VisibleKind("message", "m.id::text", searchParam(seen))+
			project("i.project_key")+searchRowFilters("i.status", "m.author", "coalesce(m.edited_at, m.created_at)", searchSince), searchWindowLimit) + `
),
` + searchMeaningMessageProjection
	return searchAsOfProjects + joinMeaningSearchArms(kinds, [...]string{issue, document, comment, ask, message}) +
		searchMeaningRankedPage(searchAsOfKeywordLegs(cut, ranksFirst, kinds), searchFusedSQL, exclude, searchAsOfTexts, searchAsOfShown, seen, kinds)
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

func cutMainKeptIssues(arm, cut, columns, walk string) string {
	walked, issues := "meaning_"+arm+"_walk", "meaning_"+arm+"_issues"
	return `meaning_` + arm + `_candidates as (
  with ` + walked + ` as materialized (
    select w.window_id, w.covers, w.item, w.distance, w.kept
      from ` + walk + `
  ),
  ` + issues + ` as materialized (
    select i.key, i.title, i.status, i.updated_at
      from (select distinct w.kept->>'issue_key' as key, w.kept->>'present_title' as title, w.kept->>'present_status' as status,
                   (w.kept->>'present_updated_at')::timestamptz as updated_at
              from ` + walked + ` w) present_issue` +
		cutMainRowThen(false, "issues", "present_issue", "i", "key", asof.IssueUnchangedAfter("present_issue", cut),
			"key", "title", "status", "updated_at") + `
  )
  select ` + columns + `, i.title as issue_title, i.status as issue_status,
         coalesce(i.updated_at, (w.kept->>'created_at')::timestamptz) as updated_at, w.distance
    from ` + walked + ` w
    left join ` + issues + ` i on i.key = w.kept->>'issue_key'
)`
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

const cutMainPresentIssue = `'present_title', present_issue.title, 'present_status', present_issue.status,
                   'present_updated_at', present_issue.updated_at`

// Read the cut and the present in the same database and under the same scan settings. Counting
// whole arms includes both the ordered walk and the tests of windows that fail before the LIMIT.
// Each case also holds each arm's walk to main's by rules 1 to 4 of the walk's acceptance
// (cutWalksHold), and each arm's reads to the bound (cutReadsCostHolds).
func TestASearchAtACutReadsWithinThePresentBoundWhenNearestItemsFail(t *testing.T) {
	t.Parallel()
	database, cut, present, then := cutReadsPair(t, false)
	mainSQL, err := asof.Bind(cutMainMeaningQuery(store.TextVersions{Cut: cut.Time()}, true, meaningOneProject), cut)
	if err != nil {
		t.Fatal(err)
	}
	main := explaintest.Statement{SQL: mainSQL, Args: then.Args}
	raw := cutWalkRawCounts(t, database, cut, then)
	cutReadsEachCase(t, database, cut, func(t *testing.T, every int, reader string) {
		now, atCut := cutReadsArmBlocks(t, database, present), cutReadsArmBlocks(t, database, then)
		label := fmt.Sprintf("changed=1/%d reader=%s", every, reader)
		cutWalksHold(t, database, raw, then, main, label)
		cutReadsCostHolds(t, now, atCut, label)
	})
}

// TestASearchAtACutKeepsMainsWindowsAndAnswers holds a search at a past time to main's, the frozen
// oracle (cutMainMeaningQuery), on the same database by the six rules of the walk's acceptance:
// rules 1 to 4 for each meaning arm's walk (cutWalkRules), rule 5 for every stage after it
// (cutStageProblems) and rule 6 for each arm's reads (cutReadsCostHolds). Each of rules 1 to 5 has
// a control, which plants the rule's fault on a copy of what the head's side gave and fails unless
// that rule's checker finds it (cutControl).
//
// It runs two scenarios of cutReadsPair's tie fixture, each in a database of its own: original,
// whose forty tied windows of each kind stand at the front of each arm's list, and
// one_message_crosses_cap, where one message holds more windows at one vector than the window
// limit (cutReadsCrossingFixture). Each adds an ask of no issue on a document of the project
// searched (cutReadsDocumentAsk), original adds an issue row with no whole-issue event in that
// project with a message and three asks on it and one in another project with one ask on it
// (cutReadsEventlessIssue), and each takes its cut at the database's now after its own writes.
// Each runs the cases of cutReadsEachCase: no item, one in twenty and one in two changed after the
// cut, each for every reader and for a reader who may see few.
//
// In each case it holds the search of the project searched (searchAsOfMeaningScopedQuery against
// main's meaningOneProject) by rules 1 to 5 (cutSearchHolds) and by rule 6's read cost for every
// arm. In original each case holds two searches more by rules 1 to 5, each a case of its own: the
// search that names no project (searchAsOfMeaningQuery against main's meaningEveryProject), whose
// ask and message arms keep every post in their item maps, and the search of the project narrowed
// by the status most of its issues hold, whose arms read each issue's status at the cut
// (searchAsOfIssueStatus). With nothing changed and every reader, it plants the controls of rules
// 1, 2 and 5 in original (cutControlTies, cutControlPage) and those of rules 3 and 4 in
// one_message_crosses_cap (cutControlCrossing), and requires there that main's message arm holds
// the run of one owner that crosses the limit, so that the scenario cannot stop testing rule 3
// unseen; in each scenario it requires that the ask arm keeps the ask of no issue on both sides
// (cutKeepsDocumentAsk); and in original it requires that each side keeps of the eventless issues'
// posts what main's test keeps (cutKeepsEventlessIssuePosts), and plants the control of the ask and
// message arms' test that a post's issue exists at the cut (cutControlEventlessIssue). There, too,
// it holds the ask arm of the search of the project searched as the route sends it before the
// embeddings project_key fill is done (searchAsOfMeaningQuery with $2 set against main's
// meaningEveryProject, cutSearchBeforeFill), and requires that each side keeps the other
// project's issue's ask (cutBeforeFillKeepsOtherProjectAsk), with a control that puts the head's
// ask map back to its test of the issue's project alone (cutControlBeforeFill).
func TestASearchAtACutKeepsMainsWindowsAndAnswers(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"original", "one_message_crosses_cap"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			crossing := scenario == "one_message_crosses_cap"
			database, _, present, pair := cutReadsPair(t, true)
			embedder := &fakeEmbedder{vectors: map[string][]float32{searchAtCutQuery: queryVector()}}
			// The server's pool records each statement it sends, so every routed page's own SQL and
			// arguments are read back (searchStatementSent) rather than assumed.
			statements := &statementCounter{}
			handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, tracer: statements, embedder: embedder})
			project, identity := pair.Args[cutArgProject].(string), pair.Args[cutArgModel].(string)
			documentAsk := cutReadsDocumentAsk(t, database, handler, served, embedder, project)
			var cut asof.Cut
			var eventless cutEventlessIssue
			if crossing {
				cut = cutReadsCrossingFixture(t, database, handler, embedder, project)
			} else {
				eventless = cutReadsEventlessIssue(t, database, handler, served, embedder, project)
				cut = cutReadsCutNow(t, database, "embeddings", "search_text_versions", "asks", "issues", "messages")
			}
			alice := model.Actor{Kind: "user", ID: "alice"}
			scoped := cutSearchAt(t, database, cut, identity, "",
				searchParameters{text: searchAtCutQuery, project: project, limit: searchDefaultLimit, who: alice})
			var others []cutSearch
			var beforeFill cutSearch
			if !crossing {
				var status string
				if err := database.Pool.QueryRow(t.Context(), `select status from public.issues where project_key = $1 group by 1 order by count(*) desc, 1 limit 1`,
					project).Scan(&status); err != nil {
					t.Fatalf("read the status most issues of %s hold: %v", project, err)
				}
				others = []cutSearch{
					cutSearchAt(t, database, cut, identity, "naming_no_project",
						searchParameters{text: searchAtCutQuery, limit: searchDefaultLimit, who: alice}),
					cutSearchAt(t, database, cut, identity, "status_"+status,
						searchParameters{text: searchAtCutQuery, project: project, status: status, limit: searchDefaultLimit, who: alice}),
				}
				beforeFill = cutSearchBeforeFill(t, database, cut, identity,
					searchParameters{text: searchAtCutQuery, project: project, limit: searchDefaultLimit, who: alice})
			}
			cutReadsEachCase(t, database, cut, func(t *testing.T, every int, reader string) {
				label := fmt.Sprintf("%s changed=1/%d reader=%s", scenario, every, reader)
				controls := every == 0 && reader == "all"
				arms, pages := cutSearchHolds(t, database, served, statements, handler, cut, scoped, label)
				switch {
				case controls && crossing:
					message := arms["message"]
					if _, _, found := cutWalkCrossing(message.main, message.limit); !found {
						t.Errorf("%s: main's message arm holds no run of one owner that crosses the limit of %d: the scenario no longer tests rule 3",
							label, message.limit)
					}
					cutControlCrossing(t, message)
				case controls:
					for _, kind := range searchIndexedKinds {
						cutControlTies(t, arms[kind])
					}
					cutControlPage(t, pages[0])
					cutKeepsEventlessIssuePosts(t, arms, eventless, label)
					cutControlEventlessIssue(t, database, scoped, cut, label)
					cutBeforeFillKeepsOtherProjectAsk(t, database, beforeFill, eventless, label)
					cutControlBeforeFill(t, database, beforeFill, eventless, label)
				}
				if controls {
					cutKeepsDocumentAsk(t, arms["ask"], documentAsk, label)
				}
				cutReadsCostHolds(t, cutReadsArmBlocks(t, database, present), cutReadsArmBlocks(t, database, scoped.live), label)
				for _, other := range others {
					t.Run(other.name, func(t *testing.T) {
						cutSearchHolds(t, database, served, statements, handler, cut, other, label+" "+other.name)
					})
				}
			})
		})
	}
}

// cutSearch is one search of TestASearchAtACutKeepsMainsWindowsAndAnswers at its cut: name, which
// names its case where it is one of a case's further searches; query, the parameters its routed
// request sends (cutRoutedPages); live, the head's statement the route sends for it, bound to the
// cut, with the arguments the route binds; main, the frozen oracle's statement of the same scope
// with those arguments (cutMainMeaningQuery); and raw, the counts of its walks' windows before any
// test (cutWalkRawCounts).
type cutSearch struct {
	name       string
	query      url.Values
	live, main explaintest.Statement
	raw        map[string]map[string]int
}

// cutSearchAt is the search parameters names at cut (cutSearch), whose windows are embedded with
// identity: its statement is the one the route picks for it once the embeddings project_key fill is
// done (meaningStatementAtACut), searchAsOfMeaningScopedQuery where it names a project and
// searchAsOfMeaningQuery where it names none, and main's is cutMainMeaningQuery of the same scope,
// meaningOneProject or meaningEveryProject, reading the posts as the route's does
// (ranksFirstAtACut).
func cutSearchAt(t *testing.T, database *store.Store, cut asof.Cut, identity, name string, parameters searchParameters) cutSearch {
	t.Helper()
	versions := store.TextVersions{Cut: cut.Time()}
	parameters.versions = &versions
	statement, _ := meaningStatementAtACut(parameters, true)
	query, scope := url.Values{"q": {parameters.text}}, meaningEveryProject
	if parameters.project != "" {
		query.Set("project", parameters.project)
		scope = meaningOneProject
	}
	if parameters.status != "" {
		query.Set("status", parameters.status)
	}
	live, err := asof.Bind(statement, cut)
	if err != nil {
		t.Fatalf("bind the head's statement of %s to the cut: %v", query.Encode(), err)
	}
	main, err := asof.Bind(cutMainMeaningQuery(versions, parameters.ranksFirstAtACut(), scope), cut)
	if err != nil {
		t.Fatalf("bind main's statement of %s to the cut: %v", query.Encode(), err)
	}
	args := searchMeaningQueryArguments(parameters, queryVector(), identity)
	search := cutSearch{name: name, query: query,
		live: explaintest.Statement{SQL: live, Args: args}, main: explaintest.Statement{SQL: main, Args: args}}
	search.raw = cutWalkRawCounts(t, database, cut, search.live)
	return search
}

// cutSearchHolds holds search at cut to main's by rules 1 to 5 of the walk's acceptance, label
// naming the case: rules 1 to 4 and the fixture's condition for every arm (cutWalksHold); rule 5
// for each arm's representative windows, ranked, legs, legs_unique, fused, totals, every routed
// page whole with its Dispatch-As-Of-Absent (cutRoutedPages) and the full reachable sequence
// (cutUnpaged); and, on every routed page, undegraded hits its reader may see, with real hits
// above the unchanged floor on the first (cutRoutedPages). It answers each arm's walks, by kind,
// and the routed pages, on which the caller plants its controls.
func cutSearchHolds(t *testing.T, database *store.Store, served *server, statements *statementCounter, handler http.Handler,
	cut asof.Cut, search cutSearch, label string) (map[string]cutWalkArm, []cutRoutedPage) {
	t.Helper()
	arms := cutWalksHold(t, database, search.raw, search.live, search.main, label)
	for _, kind := range searchIndexedKinds {
		cutStageHolds(t, fmt.Sprintf("%s representative windows of the %s arm", label, kind),
			arms[kind].head.representativeRows(), arms[kind].main.representativeRows())
	}
	// The ask columns the head leaves null (owner_artifact_id, artifact_id, block_id,
	// owner_project, owner_slug, owner_name) are display-only, read for the page from
	// the shadows (searchAsOfShown), and stay out of these reads.
	for _, stage := range []struct{ name, columns, order string }{
		{"ranked", "kind, list, id, r, pos, window_id, covers, own, updated_at", "kind, list, pos, id"},
		{"legs", "kind, list, id, r, pos, window_id, covers, own, updated_at", "kind, list, pos, id"},
		{"legs_unique", "kind, id, covers, updated_at", "kind, id"},
		{"fused", "kind, id, score, own_lead", "kind, id"},
		{"totals", "total, reachable", "total, reachable"},
	} {
		relation := "(select " + stage.columns + " from " + stage.name + ")"
		cutStageHolds(t, label+" "+stage.name, cutRelationRows(t, database, search.live, relation, stage.order),
			cutRelationRows(t, database, search.main, relation, stage.order))
	}
	pages := cutRoutedPages(t, database, served, statements, handler, cut, search.live, search.main, search.query, label)
	for _, page := range pages {
		cutStageHolds(t, label+" "+page.stage, cutResponseRows(t, page.head), cutResponseRows(t, page.main))
		cutStageHolds(t, label+" "+page.stage+" "+contracts.DispatchAsOfAbsentHeader,
			[]string{page.absent}, []string{page.expectedAbsent})
	}
	whole, mainWhole := cutReadResponse(t, database, cutUnpaged(t, search.live), 0), cutReadResponse(t, database, cutUnpaged(t, search.main), 0)
	if len(whole.Results) != whole.Reachable || len(mainWhole.Results) != mainWhole.Reachable {
		t.Errorf("%s: the unpaged reads gave %d results of %d reachable on the head's side and %d of %d on main's, not the full reachable sequence",
			label, len(whole.Results), whole.Reachable, len(mainWhole.Results), mainWhole.Reachable)
	}
	cutStageHolds(t, label+" full reachable sequence", cutResponseRows(t, whole), cutResponseRows(t, mainWhole))
	return arms, pages
}

// cutReadsPair builds the existing reads fixture and its actual scoped query shapes. With ties,
// forty windows of each kind get the same, nearest vector before the index is built.
func cutReadsPair(t *testing.T, ties bool) (*store.Store, asof.Cut, explaintest.Statement, explaintest.Statement) {
	t.Helper()
	database := storetest.Open(t)
	database.TextVersionsReachMargin = asOfReachMargin
	corpus := newAsOfSyntheticCorpus(t, cutReadsCounts.scaled(1))
	corpus.copyEvents(t, database)
	if derived, _ := deriveAsOfCorpus(t, database); !derived {
		t.Fatal("derived no present table from corpus.events")
	}
	// No step below writes issues, so the project that holds the most of them is read once here.
	var project string
	if err := database.Pool.QueryRow(t.Context(), `select project_key from public.issues group by 1 order by count(*) desc, 1 limit 1`).Scan(&project); err != nil {
		t.Fatal(err)
	}
	cut := asof.CutAt(time.UnixMicro(corpus.newest).Add(time.Hour))
	embedder := &fakeEmbedder{}
	dropAsOfSyntheticVectorIndexes(t, database)
	loadCutReadsWindows(t, database, corpus, embedder.Identity())
	if ties {
		for _, kind := range searchIndexedKinds {
			if _, err := database.Pool.Exec(t.Context(), `update public.embeddings set embedding = $2::vector
				where kind = $1 and id in (select id from public.embeddings where kind = $1 and project_key = $3
					order by id limit 40)`,
				searchMeaningArmKinds[kind], embed.Literal(angledVector(0.99, 2)), project); err != nil {
				t.Fatal(err)
			}
		}
		// A retained or seeded comment can acquire its first keyword version from an edit, with
		// no creating event. Its row and positive windows still exist; main must refuse them.
		tag, err := database.Pool.Exec(t.Context(), `update public.events set type = 'comment.edited'
			where type in ('comment.created', 'comment.answered') and payload->>'id' = (
				select split_part(split_part(id, '#', 1), '/', 2) from public.embeddings
				where kind = 'comment_block' and project_key = $1
				order by id limit 1)`, project)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("make one retained comment without a creating event: rows=%d err=%v", tag.RowsAffected(), err)
		}
	}
	fillTextVersionsPast(t, database, cut)
	asOfSyntheticFinish(t, database, "128MB", 0)
	for _, table := range []string{"events", "search_text_versions"} {
		if _, err := database.Pool.Exec(t.Context(), "vacuum analyze public."+table); err != nil {
			t.Fatal(err)
		}
	}
	recordEmbeddingProjectKeyFill(t, database, true)
	args := searchMeaningQueryArguments(searchParameters{text: searchAtCutQuery, project: project, limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}}, queryVector(), embedder.Identity())
	then, err := asof.Bind(searchAsOfMeaningScopedQuery(store.TextVersions{Cut: cut.Time()}, true, 0), cut)
	if err != nil {
		t.Fatal(err)
	}
	return database, cut, explaintest.Statement{SQL: searchKinds(0).statements().meaningScoped, Args: args},
		explaintest.Statement{SQL: then, Args: args}
}

// cutReadsEachCase runs run as a subtest of t, named changed_1_in_<every>/<reader>, for each case
// of the fixture in database at cut, in this order: no item, one in twenty and one in two changed
// after the cut (cutReadsChangeEvery, whose changes stay for the cases after them), each for every
// reader ("all") and then for a reader who may see few ("few", cutReadsFewItems, whose nodes it
// removes again after that subtest).
func cutReadsEachCase(t *testing.T, database *store.Store, cut asof.Cut, run func(t *testing.T, every int, reader string)) {
	t.Helper()
	for _, every := range []int{0, 20, 2} {
		if every > 0 {
			cutReadsChangeEvery(t, database, cut, every)
		}
		for _, reader := range []string{"all", "few"} {
			if reader == "few" {
				cutReadsFewItems(t, database, true)
			}
			t.Run(fmt.Sprintf("changed_1_in_%d/%s", every, reader), func(t *testing.T) { run(t, every, reader) })
			if reader == "few" {
				cutReadsFewItems(t, database, false)
			}
		}
	}
}

// Mutate only the inputs compared with the present. Present item rows, events and embeddings
// stay fixed, so the cut must skip changed items rather than searching new vectors.
func cutReadsChangeEvery(t *testing.T, database *store.Store, cut asof.Cut, every int) {
	t.Helper()
	for _, change := range []struct {
		sql  string
		args []any
	}{
		{`update public.search_text_versions set body = body || ' (then)' where hashtext(id) % $1 = 0 and body not like '% (then)'`,
			[]any{every}},
		{`update public.artifact_versions v set created_at = $2
		   from (select artifact_id, max(number) as number from public.artifact_versions group by 1) newest
		  where v.artifact_id = newest.artifact_id and v.number = newest.number
		    and hashtext(v.artifact_id::text) % $1 = 0`,
			[]any{every, cut.Time().Add(time.Minute)}},
	} {
		if _, err := database.Pool.Exec(t.Context(), change.sql, change.args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range []string{"search_text_versions", "artifact_versions"} {
		if _, err := database.Pool.Exec(t.Context(), "vacuum analyze public."+table); err != nil {
			t.Fatal(err)
		}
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

// cutRuleProblem is one break of the walk's acceptance that cutWalkRules or cutStageProblems
// found: rule is the rule it breaks, 1 to 5, or cutFixtureFault, and text names that rule, the arm
// or stage, and the distance and windows or rows that differ.
type cutRuleProblem struct {
	rule int
	text string
}

// cutFixtureFault is the rule of a problem of the fixture rather than of the head: main's own list
// holds a run of more than one owner that crosses the limit (cutWalkRules).
const cutFixtureFault = 0

// cutWalkSide is what one side gives one meaning arm, as cutWalkRules reads it: rows, the walk's
// own rows in its order (cutWalkWindows); eligible, how many windows of each distance pass the
// arm's test (cutWalkEligible); and representatives, each owner's representative window
// (cutWalkRepresentatives).
type cutWalkSide struct {
	rows            []string
	eligible        map[string]int
	representatives map[string]string
}

// clone is s with rows and representatives of its own, which a control may change.
func (s cutWalkSide) clone() cutWalkSide {
	return cutWalkSide{rows: slices.Clone(s.rows), eligible: s.eligible, representatives: maps.Clone(s.representatives)}
}

// representativeRows is s's representative windows in their owners' order, the rows rule 5 holds
// equal (cutStageProblems).
func (s cutWalkSide) representativeRows() []string {
	rows := make([]string, 0, len(s.representatives))
	for _, owner := range slices.Sorted(maps.Keys(s.representatives)) {
		rows = append(rows, s.representatives[owner])
	}
	return rows
}

// cutWalkRun is a run of one side's list (cutWalkRuns): the identities of every window the side
// keeps at one exact distance, in the list's order wherever they stand in it, how many of them
// each owner holds (cutWalkOwner), and whether the run crosses the limit.
type cutWalkRun struct {
	members []string
	owners  map[string]int
	crosses bool
}

// cutWalkRules holds the walk of one meaning arm, of kind, on the head's side (the live statement,
// searchAsOfMeaningScopedQuery) to main's (the frozen oracle, cutMainMeaningQuery) by rules 1 to 4
// of the walk's acceptance, and answers each break it finds, or none. limit is the arm's window
// limit (cutWalkLimit). main sorts the windows by distance alone, so it gives no order among
// windows of one exact distance, and no rule compares the order a list gives them in. A run is
// every window a side keeps at one exact distance, wherever it stands in the list; it crosses the
// limit where the side's list is full and fewer windows of its distance are kept than are eligible
// (cutWalkRuns).
//
//  1. Both sides keep the same count of each exact distance.
//  2. A run that crosses the limit on neither side holds the same windows on both.
//  3. A run that crosses the limit keeps the same count on both sides, and holds the same windows,
//     or else every window it holds on either side has one owner, and that owner's representative
//     window is the same on both.
//  4. A run that crosses the limit, has more than one owner and holds other windows on each side
//     fails; it is never passed as unknown.
//  5. Every stage after the walk is the same on both sides (cutStageProblems).
//  6. The read-cost bound, the floor, reach, visibility and the limits do not change
//     (cutReadsCostHolds, cutRoutedPages).
//
// The fixture holds no run of more than one owner that crosses the limit, since rule 4 would then
// judge two accidents of main's sort; such a run on main's side is a fault of the fixture
// (cutFixtureFault).
func cutWalkRules(kind string, limit int, head, main cutWalkSide) []cutRuleProblem {
	headRuns, mainRuns := cutWalkRuns(head, limit), cutWalkRuns(main, limit)
	distances := slices.Collect(maps.Keys(headRuns))
	for distance := range mainRuns {
		if _, held := headRuns[distance]; !held {
			distances = append(distances, distance)
		}
	}
	slices.Sort(distances)
	var problems []cutRuleProblem
	found := func(rule int, format string, args ...any) {
		problems = append(problems, cutRuleProblem{rule: rule, text: fmt.Sprintf(format, args...)})
	}
	for _, distance := range distances {
		headRun, mainRun := headRuns[distance], mainRuns[distance]
		headMembers, mainMembers := cutWalkCounts(headRun.members), cutWalkCounts(mainRun.members)
		onlyHead, onlyMain := cutWalkMissing(headMembers, mainMembers), cutWalkMissing(mainMembers, headMembers)
		differ := len(onlyHead) > 0 || len(onlyMain) > 0
		if len(headRun.members) != len(mainRun.members) {
			found(1, "rule 1: the %s arm keeps %d windows at distance %s on the head's side and %d on main's; only the head's side keeps %q, only main's %q",
				kind, len(headRun.members), distance, len(mainRun.members), onlyHead, onlyMain)
		}
		if mainRun.crosses && len(mainRun.owners) > 1 {
			found(cutFixtureFault, "fixture fault: main's %s arm keeps a run of %d windows of %d owners at distance %s that crosses the limit of %d, which rule 4 would judge by an accident of main's sort; its owners: %v",
				kind, len(mainRun.members), len(mainRun.owners), distance, limit, mainRun.owners)
		}
		if !headRun.crosses && !mainRun.crosses {
			if differ {
				found(2, "rule 2: the %s arm's run at distance %s does not cross the limit of %d and holds other windows on each side; only the head's side keeps %q, only main's %q",
					kind, distance, limit, onlyHead, onlyMain)
			}
			continue
		}
		if len(headRun.members) != len(mainRun.members) {
			found(3, "rule 3: the %s arm's run at distance %s crosses the limit of %d and keeps %d windows on the head's side and %d on main's",
				kind, distance, limit, len(headRun.members), len(mainRun.members))
		}
		if !differ {
			continue
		}
		owners := make(map[string]int)
		for _, run := range []cutWalkRun{headRun, mainRun} {
			for owner, count := range run.owners {
				owners[owner] += count
			}
		}
		if len(owners) > 1 {
			found(4, "rule 4: the %s arm's run at distance %s crosses the limit of %d, has %d owners and holds other windows on each side; only the head's side keeps %q, only main's %q",
				kind, distance, limit, len(owners), onlyHead, onlyMain)
			continue
		}
		for owner := range owners {
			if head.representatives[owner] != main.representatives[owner] {
				found(3, "rule 3: the %s arm's run at distance %s crosses the limit of %d with the one owner %s and holds other windows on each side (only the head's side keeps %q, only main's %q), and that owner's representative window differs: the head's %s, main's %s",
					kind, distance, limit, owner, onlyHead, onlyMain, head.representatives[owner], main.representatives[owner])
			}
		}
	}
	return problems
}

// cutWalkRuns is each run of side's list, by its exact distance: a run crosses limit where the
// list is full, as long as limit, and keeps fewer windows than side.eligible holds for its
// distance.
func cutWalkRuns(side cutWalkSide, limit int) map[string]cutWalkRun {
	runs := make(map[string]cutWalkRun)
	for _, row := range side.rows {
		identity, distance := cutWalkWindow(row)
		run := runs[distance]
		if run.owners == nil {
			run.owners = make(map[string]int)
		}
		run.members = append(run.members, identity)
		run.owners[cutWalkOwner(identity)]++
		runs[distance] = run
	}
	full := len(side.rows) == limit
	for distance, run := range runs {
		run.crosses = full && len(run.members) < side.eligible[distance]
		runs[distance] = run
	}
	return runs
}

// cutWalkCrossing is the run of side's list, the first by distance, that crosses limit with one
// owner, and false where none does.
func cutWalkCrossing(side cutWalkSide, limit int) (string, cutWalkRun, bool) {
	runs := cutWalkRuns(side, limit)
	for _, distance := range slices.Sorted(maps.Keys(runs)) {
		if run := runs[distance]; run.crosses && len(run.owners) == 1 {
			return distance, run, true
		}
	}
	return "", cutWalkRun{}, false
}

// cutStageProblems holds one stage after the walk, on the head's side and main's, by rule 5 of the
// walk's acceptance (cutWalkRules): each stage's rows come in an order its keys give in full, so
// the two sides hold the same rows, row for row. It answers one problem for a stage whose rows
// differ, naming how many and the first, or none.
func cutStageProblems(stage string, head, main []string) []cutRuleProblem {
	differ, first := 0, -1
	for at := range max(len(head), len(main)) {
		if cutRowAt(head, at) != cutRowAt(main, at) {
			differ++
			if first < 0 {
				first = at
			}
		}
	}
	if differ == 0 {
		return nil
	}
	return []cutRuleProblem{{rule: 5, text: fmt.Sprintf("rule 5: %s differs at %d rows, of %d on the head's side and %d on main's, the first at row %d: the head's %s, main's %s",
		stage, differ, len(head), len(main), first, cutRowAt(head, first), cutRowAt(main, first))}}
}

// cutRowAt is rows' row at, or "(end)" past its last.
func cutRowAt(rows []string, at int) string {
	if at < len(rows) {
		return rows[at]
	}
	return "(end)"
}

// cutWalkWindow splits a row of a walk (cutWalkWindows) into its window's identity and its exact
// distance, at its last colon: no distance holds one.
func cutWalkWindow(row string) (identity, distance string) {
	at := strings.LastIndexByte(row, ':')
	if at < 0 {
		return row, ""
	}
	return row[:at], row[at+1:]
}

// cutWalkOwner is the item a window of identity belongs to: its window id up to #, all of an issue
// window's id, which is the issue's key.
func cutWalkOwner(identity string) string {
	window, _, _ := strings.Cut(identity, ":")
	owner, _, _ := strings.Cut(window, "#")
	return owner
}

// cutWalkCounts is how many times members holds each of its members.
func cutWalkCounts(members []string) map[string]int {
	counts := make(map[string]int, len(members))
	for _, member := range members {
		counts[member]++
	}
	return counts
}

// cutWalkDistances is how many of rows, rows of a walk (cutWalkWindows), stand at each distance.
func cutWalkDistances(rows []string) map[string]int {
	counts := make(map[string]int)
	for _, row := range rows {
		_, distance := cutWalkWindow(row)
		counts[distance]++
	}
	return counts
}

// cutWalkMissing is each member of want that got holds fewer times, sorted, with how many times
// fewer where that is more than one.
func cutWalkMissing(want, got map[string]int) []string {
	var missing []string
	for _, member := range slices.Sorted(maps.Keys(want)) {
		switch short := want[member] - got[member]; {
		case short == 1:
			missing = append(missing, member)
		case short > 1:
			missing = append(missing, fmt.Sprintf("%s (%d times)", member, short))
		}
	}
	return missing
}

// cutWalkOrderBreaks is each place where rows, rows of a walk (cutWalkWindows), give a distance
// below the one before it. No rule fails one: the walk runs under hnsw.iterative_scan =
// relaxed_order (searchMeaningScan), which may give one, and cutWalksHold logs them.
func cutWalkOrderBreaks(rows []string) []string {
	var breaks []string
	previous, previousText := math.Inf(-1), ""
	for at, row := range rows {
		_, text := cutWalkWindow(row)
		distance, _ := strconv.ParseFloat(text, 64)
		if distance < previous {
			breaks = append(breaks, fmt.Sprintf("row %d at %s after %s", at, text, previousText))
		}
		previous, previousText = distance, text
	}
	return breaks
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
// (searchMeaningQueryArguments): of searchQueryBase's, the project ($2), the offset ($6) and the
// depth of each kind's list and of the issue arm's limit ($7, contracts.SearchKindDepth); then the
// query's vector ($9) and the model ($11).
const (
	cutArgProject = 1
	cutArgOffset  = 5
	cutArgDepth   = 6
	cutArgVector  = 8
	cutArgModel   = 10
)

// cutMeaningColumns names the columns of a meaning_<kind> relation by position. Every arm is a
// member of the kinds union (searchMeaningRankedPage), so each has the keyword legs' seventeen
// columns in this order; meaning_document's own select names two of them id (its bare artifact id
// column and id::text), so it is read only through this list.
const cutMeaningColumns = "kind, list, issue_key, owner_artifact_id, artifact_id, id, block_id, window_id, covers, " +
	"issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at, own, r"

// cutWalkArm is one meaning arm of a case on the head's side and main's (cutWalkArmOf): its kind,
// its window limit (cutWalkLimit), each side, and unlimited, the rows of main's walk of the arm
// with its limit removed where cutWalkEligible read them, nil where the raw counts decided.
type cutWalkArm struct {
	kind       string
	limit      int
	head, main cutWalkSide
	unlimited  []string
}

// cutWalksHold holds the walk of each meaning arm in live, the head's statement, to its walk in
// main by rules 1 to 4 of the walk's acceptance and the fixture's condition (cutWalkRules): it
// logs each arm's counts, where its eligible windows come from and each place where either side's
// list breaks distance order (cutWalkOrderBreaks), which fails nothing, and fails the test on each
// problem the rules find. raw is cutWalkRawCounts' for the fixture, and label names the case. It
// answers each arm it read, by kind, for the checks after it.
func cutWalksHold(t *testing.T, database *store.Store, raw map[string]map[string]int, live, main explaintest.Statement, label string) map[string]cutWalkArm {
	t.Helper()
	arms := make(map[string]cutWalkArm, len(searchIndexedKinds))
	for _, kind := range searchIndexedKinds {
		arm := cutWalkArmOf(t, database, raw[kind], live, main, kind)
		eligibility := "the raw counts, which no full list falls short of"
		if arm.unlimited != nil {
			eligibility = fmt.Sprintf("main's walk without its limit, %d windows", len(arm.unlimited))
		}
		t.Logf("%s: the %s arm keeps %d windows on the head's side and %d on main's, against the limit of %d; its eligible windows are counted from %s",
			label, kind, len(arm.head.rows), len(arm.main.rows), arm.limit, eligibility)
		for _, side := range []struct {
			name string
			rows []string
		}{{"the head's", arm.head.rows}, {"main's", arm.main.rows}} {
			breaks := cutWalkOrderBreaks(side.rows)
			t.Logf("%s: the %s arm's list on %s side breaks distance order at %d places: %q", label, kind, side.name, len(breaks), breaks)
		}
		for _, problem := range cutWalkRules(kind, arm.limit, arm.head, arm.main) {
			t.Errorf("%s: %s", label, problem.text)
		}
		arms[kind] = arm
	}
	return arms
}

// cutWalkArmOf reads the meaning arm of kind in live, the head's statement, and in main: each
// side's walk (cutWalkWindows) and representative windows (cutWalkRepresentatives), and the
// eligible windows both share (cutWalkEligible), from raw, the arm's counts before any test.
func cutWalkArmOf(t *testing.T, database *store.Store, raw map[string]int, live, main explaintest.Statement, kind string) cutWalkArm {
	t.Helper()
	arm := cutWalkArm{kind: kind, limit: cutWalkLimit(kind),
		head: cutWalkSide{rows: cutWalkWindows(t, database, live, kind), representatives: cutWalkRepresentatives(t, database, live, kind)},
		main: cutWalkSide{rows: cutWalkWindows(t, database, main, kind), representatives: cutWalkRepresentatives(t, database, main, kind)}}
	eligible, unlimited := cutWalkEligible(t, database, main, kind, arm.limit, raw, arm.head.rows, arm.main.rows)
	arm.head.eligible, arm.main.eligible, arm.unlimited = eligible, eligible, unlimited
	return arm
}

// cutWalkWindows is the rows the walk of the meaning arm of kind in statement keeps, in the walk's
// own order: each its window's identity and, after a colon, its exact distance as distance::text
// gives it (float8's shortest exact form). An issue window's identity is its id, the issue's key,
// and every other window's is its id and, after a colon, its covers.
//
// It reads the walk's own output. Where the candidates join the walk to its issues afterwards,
// whose rows do not come in the walk's order, the walk is the MATERIALIZED member
// meaning_<kind>_walk of meaning_<kind>_candidates' own WITH list (searchAsOfKeptIssues,
// cutMainKeptIssues), and it reads that member, raised into the statement's own WITH list
// (cutWalkHoisted): for the comment and document arms on both sides, and for the ask and message
// arms on the head's side. Elsewhere it reads meaning_<kind>_candidates, which selects straight
// from the walk with no join: for the issue arm on both sides, and for the ask and message arms on
// main's (cutMainMeaningBody). It reads both sides under the meaning scan's settings
// (cutReadStrings).
func cutWalkWindows(t *testing.T, database *store.Store, statement explaintest.Statement, kind string) []string {
	t.Helper()
	columns, walk := "window_id || ':' || covers::text || ':' || distance::text", "meaning_"+kind+"_candidates"
	if kind == "issue" {
		columns = "id || ':' || distance::text"
	}
	if kind == "comment" || kind == "document" || strings.Contains(statement.SQL, cutWalkOpener(kind)) {
		statement.SQL, walk = cutWalkHoisted(t, statement.SQL, kind), "meaning_"+kind+"_walk"
	}
	rows := cutReadStrings(t, database, cutReading(t, statement, "select "+columns+" from "+walk))
	for _, row := range rows {
		if _, distance := cutWalkWindow(row); distance == "" {
			t.Fatalf("the %s arm's walk gave the row %q, with no distance", kind, row)
		} else if _, err := strconv.ParseFloat(distance, 64); err != nil {
			t.Fatalf("the %s arm's walk gave the row %q, whose distance does not read: %v", kind, row, err)
		}
	}
	return rows
}

// cutWalkOpener is the text that opens the candidates of the arm of kind where they hold the
// arm's walk as the MATERIALIZED member meaning_<kind>_walk of their own WITH list
// (searchAsOfKeptIssues, cutMainKeptIssues).
func cutWalkOpener(kind string) string {
	return "meaning_" + kind + "_candidates as (\n  with meaning_" + kind + "_walk as materialized ("
}

// cutWalkHoisted is sql with the walk of an arm whose candidates hold it (cutWalkOpener), the
// MATERIALIZED member meaning_<kind>_walk of meaning_<kind>_candidates' own WITH list, raised into
// the statement's WITH list in the candidates' place, where a select can read it, and the
// candidates after it, reading it there: the comment and document arms' walk on both sides, and
// the ask and message arms' on the head's (cutWalkWindows). The walk's text and its
// materialization stay as they were.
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
// statement, by its owner (cutWalkOwner of its window id, or its id where it has none, as an issue
// has): the row meaning_<kind> gives the item, its kind, id, window_id, covers and r, as JSON.
func cutWalkRepresentatives(t *testing.T, database *store.Store, statement explaintest.Statement, kind string) map[string]string {
	t.Helper()
	rows := cutRelationRows(t, database, statement, "(select kind, id, window_id, covers, r from meaning_"+kind+" m("+cutMeaningColumns+"))", "id")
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
	arms := make(map[string]string, len(searchMeaningArmKinds))
	windowKinds := make([]string, 0, len(searchMeaningArmKinds))
	for arm, window := range searchMeaningArmKinds {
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
// at every distance, and answers that walk's counts and its rows. Elsewhere every full list keeps
// at least raw's count of each such distance, so no run crosses the limit, and it answers raw. raw
// is no eligibility of its own: cutReadsPair renames the creating event of one comment of the tie
// group, and that comment's windows fail main's test.
func cutWalkEligible(t *testing.T, database *store.Store, main explaintest.Statement, kind string, limit int, raw map[string]int, sides ...[]string) (map[string]int, []string) {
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
				unlimited := cutWalkWindows(t, database, cutWalkUnlimited(t, main, kind), kind)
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
	walk := "x.kind = '" + searchMeaningArmKinds[kind] + "' and x.embedding is not null"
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

// cutReading is statement with final in place of its final select, the page, which it keeps as a
// member of its WITH list that nothing reads, so that the member still types every parameter the
// page reads.
func cutReading(t *testing.T, statement explaintest.Statement, final string) explaintest.Statement {
	t.Helper()
	boundary := strings.Index(statement.SQL, "\nselect t.total,")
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

// cutRelationRows is each row of relation, a relation of statement's WITH list or a select over
// one, as JSON, in the order order gives (cutReading, cutReadStrings).
func cutRelationRows(t *testing.T, database *store.Store, statement explaintest.Statement, relation, order string) []string {
	t.Helper()
	return cutReadStrings(t, database, cutReading(t, statement, "select to_jsonb(cut_row)::text from "+relation+" cut_row order by "+order))
}

// cutStageHolds fails the test on each rule 5 problem of stage (cutStageProblems), and logs both
// sides' rows of a stage that differs.
func cutStageHolds(t *testing.T, stage string, head, main []string) {
	t.Helper()
	problems := cutStageProblems(stage, head, main)
	for _, problem := range problems {
		t.Errorf("%s", problem.text)
	}
	if len(problems) > 0 {
		t.Logf("%s on the head's side: %s", stage, asJSON(t, head))
		t.Logf("%s on main's side: %s", stage, asJSON(t, main))
	}
}

// cutControl fails the test unless problems, what a checker found where a control planted one
// fault (plant names it), hold a problem of rule, the rule that fault breaks.
func cutControl(t *testing.T, rule int, plant string, problems []cutRuleProblem) {
	t.Helper()
	found := make([]string, len(problems))
	for at, problem := range problems {
		if problem.rule == rule {
			t.Logf("the control of rule %d planted %s, and the checker found it: %s", rule, plant, problem.text)
			return
		}
		found[at] = problem.text
	}
	t.Errorf("the control of rule %d planted %s, and the checker found no problem of rule %d; it found %q", rule, plant, rule, found)
}

// cutControlTies plants the faults of rules 1 and 2 on copies of what the head's side gave the
// arm's tie group, the run at the least distance of its list (cutReadsPair's forty tied windows),
// and fails the test unless cutWalkRules finds each (cutControl). For rule 1, one window of the
// group moves to the distance of the list's first window beyond the group. For rule 2, that window
// and the one beyond swap places, each keeping its row's distance, so that the group, which does
// not cross the limit, holds a window main's does not.
func cutControlTies(t *testing.T, arm cutWalkArm) {
	t.Helper()
	least, tie := math.Inf(1), ""
	for _, row := range arm.head.rows {
		_, text := cutWalkWindow(row)
		if distance, _ := strconv.ParseFloat(text, 64); distance < least {
			least, tie = distance, text
		}
	}
	if len(cutWalkRuns(arm.head, arm.limit)[tie].members) < 2 {
		t.Errorf("the %s arm's list on the head's side holds no tie group at its least distance %s: the controls of rules 1 and 2 have nothing to plant on", arm.kind, tie)
		return
	}
	member, beyond := -1, -1
	for at, row := range arm.head.rows {
		switch _, distance := cutWalkWindow(row); {
		case distance == tie && member < 0:
			member = at
		case distance != tie && beyond < 0:
			beyond = at
		}
	}
	if beyond < 0 {
		t.Errorf("the %s arm's list on the head's side holds no window beyond its tie group at %s: the controls of rules 1 and 2 have nothing to plant on", arm.kind, tie)
		return
	}
	memberIdentity, _ := cutWalkWindow(arm.head.rows[member])
	beyondIdentity, beyondDistance := cutWalkWindow(arm.head.rows[beyond])

	moved := arm.head.clone()
	moved.rows[member] = memberIdentity + ":" + beyondDistance
	cutControl(t, 1, fmt.Sprintf("the %s arm's window %s moved from distance %s to %s on the head's side", arm.kind, memberIdentity, tie, beyondDistance),
		cutWalkRules(arm.kind, arm.limit, moved, arm.main))

	swapped := arm.head.clone()
	swapped.rows[member], swapped.rows[beyond] = beyondIdentity+":"+tie, memberIdentity+":"+beyondDistance
	cutControl(t, 2, fmt.Sprintf("the %s arm's window %s of the tie group at distance %s swapped with %s at %s on the head's side", arm.kind, memberIdentity, tie, beyondIdentity, beyondDistance),
		cutWalkRules(arm.kind, arm.limit, swapped, arm.main))
}

// cutControlCrossing plants the faults of rules 3 and 4 on copies of what the head's side gave the
// arm's run of one owner that crosses the limit (cutWalkCrossing; cutReadsCrossingFixture's
// message), and fails the test unless cutWalkRules finds each (cutControl). Both take the window
// they plant from main's walk of the arm without its limit (cutWalkArm.unlimited), one that
// neither side keeps. For rule 3, a window of the run's distance takes the place of one the head
// kept, and the owner's representative window moves to it: rule 3 judges a representative only
// where the run's windows differ. For rule 4, a window of another owner takes that place, so that
// the head's run has two owners and holds a window main's does not, while main's own run keeps its
// one owner.
func cutControlCrossing(t *testing.T, arm cutWalkArm) {
	t.Helper()
	distance, run, crossing := cutWalkCrossing(arm.head, arm.limit)
	if !crossing {
		t.Errorf("the %s arm's list on the head's side holds no run of one owner that crosses the limit of %d: the controls of rules 3 and 4 have nothing to plant on", arm.kind, arm.limit)
		return
	}
	owner := cutWalkOwner(run.members[0])
	kept := make(map[string]bool, len(arm.head.rows)+len(arm.main.rows))
	for _, row := range slices.Concat(arm.head.rows, arm.main.rows) {
		identity, _ := cutWalkWindow(row)
		kept[identity] = true
	}
	var substitute, stranger string
	for _, row := range arm.unlimited {
		identity, at := cutWalkWindow(row)
		if kept[identity] {
			continue
		}
		if substitute == "" && at == distance {
			substitute = identity
		}
		if stranger == "" && cutWalkOwner(identity) != owner {
			stranger = identity
		}
	}
	if substitute == "" || stranger == "" {
		t.Errorf("main's %s arm without its limit holds no window that neither side keeps at distance %s (%q) or of an owner other than %s (%q): the controls of rules 3 and 4 have nothing to plant",
			arm.kind, distance, substitute, owner, stranger)
		return
	}
	first := slices.IndexFunc(arm.head.rows, func(row string) bool {
		_, at := cutWalkWindow(row)
		return at == distance
	})
	replaced, _ := cutWalkWindow(arm.head.rows[first])

	moved := arm.head.clone()
	moved.rows[first] = substitute + ":" + distance
	representative := moved.representatives[owner]
	var shown struct {
		WindowID string `json:"window_id"`
	}
	if err := json.Unmarshal([]byte(representative), &shown); err != nil {
		t.Fatalf("read the representative window of %s, %q: %v", owner, representative, err)
	}
	window, _, _ := strings.Cut(substitute, ":")
	moved.representatives[owner] = strings.Replace(representative, `"`+shown.WindowID+`"`, `"`+window+`"`, 1)
	if moved.representatives[owner] == representative {
		t.Errorf("the representative window of %s, %s, does not move to %s: the control of rule 3 plants nothing", owner, representative, window)
		return
	}
	cutControl(t, 3, fmt.Sprintf("the %s arm's window %s, which neither side keeps, in place of %s at distance %s, and %s's representative window moved to it, on the head's side",
		arm.kind, substitute, replaced, distance, owner), cutWalkRules(arm.kind, arm.limit, moved, arm.main))

	mixed := arm.head.clone()
	mixed.rows[first] = stranger + ":" + distance
	cutControl(t, 4, fmt.Sprintf("the %s arm's window %s, of another owner, in place of %s at distance %s on the head's side", arm.kind, stranger, replaced, distance),
		cutWalkRules(arm.kind, arm.limit, mixed, arm.main))
}

// cutControlPage plants the fault of rule 5 on a copy of what the head's side gave one routed page,
// its first result's rank one float64 step higher, and fails the test unless cutStageProblems finds
// it (cutControl).
func cutControlPage(t *testing.T, page cutRoutedPage) {
	t.Helper()
	if len(page.head.Results) == 0 {
		t.Errorf("the %s holds no result on the head's side: the control of rule 5 has nothing to plant on", page.stage)
		return
	}
	planted := page.head
	planted.Results = slices.Clone(page.head.Results)
	planted.Results[0].Rank = math.Nextafter(planted.Results[0].Rank, math.Inf(1))
	cutControl(t, 5, fmt.Sprintf("the rank of the first result of the %s one float64 step higher on the head's side", page.stage),
		cutStageProblems(page.stage, cutResponseRows(t, planted), cutResponseRows(t, page.main)))
}

// cutSearchRoute is the route a routed page is served by, the key of asof.AbsentFields that its
// Dispatch-As-Of-Absent is held to.
const cutSearchRoute = "GET /api/v1/search/results"

// cutRoutedPage is one page of the routed search at a cut (cutRoutedPages): stage, which names it
// in a problem; head and main, what the routed statement and main's, with the routed arguments,
// give on a second run, through the production scanner (cutReadResponse); and the
// Dispatch-As-Of-Absent the route answered, absent, and the one main's page gives, expectedAbsent.
type cutRoutedPage struct {
	stage                  string
	head, main             model.SearchResponse
	absent, expectedAbsent string
}

// cutRoutedPages reads every page of the routed search of query at cut, at the default page size,
// from offset 0 until neither the routed statement nor main's has a reachable row left. Each page
// is one request through the route, as alice, which must answer undegraded and, at offset 0, with
// a result at least, since the fixture's positive vectors give real hits above the unchanged
// similarity floor. Its own meaning statement is captured (searchStatementSent) and held to live at
// the page's offset (cutRoutedStatement), and each hit it returns is held visible to alice
// (cutHitsVisible). The routed statement, and main with the routed arguments, then each run again,
// read through the production scanner, and the routed statement's second run must give the routed
// answer's results, ranks and counts, so that a comparison of the two runs compares the routed page.
// main's page gives the Dispatch-As-Of-Absent the routed page must carry (cutExpectedAbsent).
func cutRoutedPages(t *testing.T, database *store.Store, served *server, statements *statementCounter, handler http.Handler, cut asof.Cut, live, main explaintest.Statement, query url.Values, label string) []cutRoutedPage {
	t.Helper()
	capture := &cutCapture{handler: handler}
	var pages []cutRoutedPage
	for offset := 0; ; offset += searchDefaultLimit {
		paged := maps.Clone(query)
		if offset > 0 {
			paged.Set("offset", strconv.Itoa(offset))
		}
		page := cutRoutedPage{stage: fmt.Sprintf("routed page at offset %d", offset)}
		capture.last = nil
		routed := searchStatementSent(t, statements, capture, withAsOf(t, "/api/v1/search/results?"+paged.Encode(), cut), cut.String(), "meaning statements",
			func(sql string) bool { return strings.Contains(sql, "meaning_comment_candidates") },
			func(answer model.SearchResponse) string {
				if answer.Degraded != "" {
					return fmt.Sprintf("answered degraded %q: the routed page ran no undegraded meaning statement", answer.Degraded)
				}
				if offset == 0 && len(answer.Results) == 0 {
					return "answered no results: the fixture's positive vectors give real hits above the unchanged similarity floor"
				}
				return ""
			})
		if capture.last == nil {
			t.Fatalf("%s %s: the routed answer was not recorded", label, page.stage)
		}
		cutRoutedStatement(t, routed, live, offset, label+" "+page.stage)
		answered := decodeBody[model.SearchResponse](t, capture.last)
		cutHitsVisible(t, database, answered.Results, routed.Args[len(routed.Args)-1], label+" "+page.stage)
		page.head = cutReadResponse(t, database, routed, offset)
		page.main = cutReadResponse(t, database, explaintest.Statement{SQL: main.SQL, Args: routed.Args}, offset)
		page.absent = capture.last.Header().Get(contracts.DispatchAsOfAbsentHeader)
		page.expectedAbsent = cutExpectedAbsent(t, served, cut, page.main)
		if !slices.Equal(cutIdentities(answered), cutIdentities(page.head)) || answered.Total != page.head.Total || answered.Reachable != page.head.Reachable {
			t.Errorf("%s %s: a second run of the routed statement gives %q, total %d, reachable %d, not the routed answer's %q, total %d, reachable %d",
				label, page.stage, cutIdentities(page.head), page.head.Total, page.head.Reachable, cutIdentities(answered), answered.Total, answered.Reachable)
		}
		pages = append(pages, page)
		if offset+searchDefaultLimit >= max(page.head.Reachable, page.main.Reachable) {
			return pages
		}
	}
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
// scanned results at cut: the search handler's /query/broadened, which it leaves out of every
// answer at a cut (server.search), and what served.searchAsksAtTheCut leaves out of the page's ask
// hits (searchAskBlocksMovedStatement and asof.AsksWordingUnknownStatement, sent through the store
// bound to cut as a routed request's context binds them), named by pastAnswer.WriteHeader
// (asof.WriteHeaders). dispatchRequest sends no Dispatch-Trees header, so the routed page reads no
// display trees.
func cutExpectedAbsent(t *testing.T, served *server, cut asof.Cut, page model.SearchResponse) string {
	t.Helper()
	answer := &pastAnswer{ResponseWriter: httptest.NewRecorder(), route: cutSearchRoute, cut: cut, misnamed: misnamedAbsent}
	ctx := context.WithValue(asof.WithCut(t.Context(), cut), pastAnswerKey{}, answer)
	leaveOut(ctx, "/query/broadened")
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
func cutReadResponse(t *testing.T, database *store.Store, statement explaintest.Statement, offset int) model.SearchResponse {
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
	// scanSearchRows reads every row; its limit is recorded in the answer and truncates nothing.
	response, err := scanSearchRows(rows, searchAtCutQuery, searchDefaultLimit, offset, false)
	if err != nil {
		t.Fatalf("scan the meaning statement's rows: %v", err)
	}
	return response
}

// cutResponseRows is response as rule 5 holds it (cutStageProblems): each result whole, at its
// position, as JSON that holds every field scanSearchRows fills and the rank's exact float64 bits,
// then a last row of its total and reachable counts.
func cutResponseRows(t *testing.T, response model.SearchResponse) []string {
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
func cutIdentities(response model.SearchResponse) []string {
	identities := make([]string, len(response.Results))
	for at, result := range response.Results {
		identities[at] = fmt.Sprintf("%s:%s:%016x", result.Kind, result.ID, math.Float64bits(result.Rank))
	}
	return identities
}

// cutHitsVisible fails the test on each of results that actor, a visibility argument
// (refs.VisibilityArg), may not see.
func cutHitsVisible(t *testing.T, database *store.Store, results []model.SearchResult, actor any, label string) {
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
	boundary := strings.Index(statement.SQL, "\nselect t.total,")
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

// cutReadsCrossingFixture adds the scenario one_message_crosses_cap to cutReadsPair's tie fixture:
// a message of project's first issue, whose two paragraphs are two real blocks, with
// searchWindowCandidates+3 windows at one vector nearer the query's than any other window
// (crowdOnePostsWindows), their covers alternating between the two blocks. The message arm's list
// then fills with windows of that one message, and its run crosses the window limit with one
// owner, rule 3's case (cutWalkRules). It answers the new cut, the database's now, once the keyword
// table's fill has reached it (cutReadsCutNow).
func cutReadsCrossingFixture(t *testing.T, database *store.Store, handler http.Handler, embedder *fakeEmbedder, project string) asof.Cut {
	t.Helper()
	ctx := t.Context()
	var issue string
	if err := database.Pool.QueryRow(ctx, `select key from public.issues where project_key = $1 order by key limit 1`, project).Scan(&issue); err != nil {
		t.Fatalf("read the first issue of %s: %v", project, err)
	}
	message := createIssueMessage(t, handler, issue, map[string]any{"body": "First wibbleflorp passage.\n\nSecond wibbleflorp passage."}, "alice")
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
	crowdOnePostsWindows(t, database, embedder, "message", message.ID, project, searchWindowCandidates+3, angledVector(0.999, 2))
	if _, err := database.Pool.Exec(ctx, `update public.embeddings
		set covers = array[case when substring(id from '#c([0-9]+)$')::int % 2 = 0 then $2::text else $3::text end]
		where kind = 'message_block' and id like $1`, "message/"+message.ID+"#c%", blocks[0], blocks[1]); err != nil {
		t.Fatalf("cover the windows of message %s with its blocks: %v", message.ID, err)
	}
	cut := cutReadsCutNow(t, database, "embeddings", "search_text_versions", "message_blocks")
	t.Logf("one_message_crosses_cap: message %s holds %d windows at a cosine of 0.999, against the window limit of %d, covering its blocks %q; the cut is %s",
		message.ID, searchWindowCandidates+3, searchWindowCandidates, blocks, cut)
	return cut
}

// cutReadsDocumentAsk adds to cutReadsPair's fixture, in project, an ask of no issue: alice's ask
// on a document of project (createProjectDocument), with one window of kind ask_part at a cosine
// of 0.98 with the query's vector, nearer than every window of the corpus (0.3 to 0.95,
// loadCutReadsWindows) and farther than the tie group's (0.99, cutReadsPair), so that the ask arm's
// walk keeps it while the tie group stays the least distance of its list (cutControlTies). Its
// project is its document's, which the ask arm's item map reads through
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

// cutKeepsDocumentAsk fails the test unless the ask arm's walk keeps a window of ask, the ask of no
// issue cutReadsDocumentAsk wrote, on the head's side and on main's (arm, cutWalkArmOf): a search
// of one project whose ask map took an ask's project from its issue alone would drop it on the
// head's side, and a fixture whose walk no longer reaches it would test nothing.
func cutKeepsDocumentAsk(t *testing.T, arm cutWalkArm, ask, label string) {
	t.Helper()
	owner := refs.ItemAsk.WindowOwnerKey(ask)
	for _, side := range []struct {
		name string
		rows []string
	}{{"the head's", arm.head.rows}, {"main's", arm.main.rows}} {
		if !slices.ContainsFunc(side.rows, func(row string) bool { return cutWalkOwner(row) == owner }) {
			t.Errorf("%s: the ask arm's walk on %s side keeps no window of the ask %s, which has no issue and is on a document of the project searched",
				label, side.name, ask)
		}
	}
}

// cutEventlessIssue is what cutReadsEventlessIssue wrote: issue, the key of the issue row with no
// whole-issue event in the project searched; message, the id of the message on it; the ids of its
// three asks: noBlock, with no block, blockHere, whose block is in a document of the project
// searched, and blockElsewhere, whose block is in a document of another project; otherIssue, the
// key of an issue row with no whole-issue event in that other project; and otherAsk, the id of its
// one ask, whose block is in a document of the project searched.
type cutEventlessIssue struct {
	issue, message, noBlock, blockHere, blockElsewhere, otherIssue, otherAsk string
}

// cutReadsEventlessIssue adds to cutReadsPair's fixture, in project, an issue row with no
// whole-issue event, inserted into public.issues as cmd/dispatch-seed's writeIssues writes its
// rows (write_core.go): created now, before the cut the caller takes after it, and updated a day
// later, after that cut, so that the issues shadow holds no issue at the cut and
// asof.IssueUnchangedAfter does not hold of the row. On it alice writes a message and three asks
// through their routes, so that the keyword table holds each post's version at the cut and the
// asks shadow holds each ask there; each route appends an event of its own, which names the issue
// as its owner and is no whole-issue event. Of the asks, one has no block, one's block is in a
// document of project (createProjectDocument), and one's is in a document of another project,
// inserted into public.artifacts as cmd/dispatch-seed's writeDocument writes one (write_docs.go).
// It adds a second such issue row in that other project, with one ask whose block is in the
// document of project: the shape the seed's planAsks gives a block ask, as the third ask's is, and
// no route gives one, which only a statement whose walk reads every project's windows reads
// (cutBeforeFillKeepsOtherProjectAsk). Each block is written onto its ask's row as
// cmd/dispatch-seed's writeAsks writes one (write_items.go). Both documents are written before the
// cut, since main's test reads a document's project at the cut.
//
// Each post has one window, at a cosine of its own with the query's vector: nearer than every
// window of the corpus (0.3 to 0.95, loadCutReadsWindows) and farther than the tie group's (0.99,
// cutReadsPair), and each ask's farther than the ask of no issue's too (0.98,
// cutReadsDocumentAsk), so that each walk reaches it and no run of more than one owner stands at a
// limit. The windows are inserted with no project, and embeddings_project_key_label (migration
// 20261110064913) gives each its owner's, which for each of them is its issue's project: the test
// fails otherwise, since a search of one project walks that project's windows alone. It fails,
// too, where a whole-issue event of either issue exists once the writes are done: each row must
// stay one with no whole-issue event. It waits for the server's detached work on the writes
// (awaitBackgroundWrites, safeHorizon) before it writes the windows.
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
	row.message = createIssueMessage(t, handler, row.issue, map[string]any{"body": "The soundings of the shoal came back."}, "alice").ID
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
		{"message_block", refs.ItemMessage.WindowOwnerKey(row.message), project, 0.985},
		{"ask_part", refs.ItemAsk.WindowOwnerKey(row.noBlock), project, 0.975},
		{"ask_part", refs.ItemAsk.WindowOwnerKey(row.blockHere), project, 0.97},
		{"ask_part", refs.ItemAsk.WindowOwnerKey(row.blockElsewhere), project, 0.965},
		{"ask_part", refs.ItemAsk.WindowOwnerKey(row.otherAsk), other, 0.96},
	} {
		var labelled string
		if err := database.Pool.QueryRow(ctx, `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
			values ($1, $2, 'a window of a post on an issue with no whole-issue event', md5($2), md5($2), $3, $4::vector, now(), array['b1'])
			returning coalesce(project_key, '')`,
			window.kind, window.owner+"#c1", embedder.Identity(), embed.Literal(angledVector(window.cosine, 2))).Scan(&labelled); err != nil {
			t.Fatalf("write the window of %s: %v", window.owner, err)
		}
		if labelled != window.project {
			t.Fatalf("the window of %s took the project %q from embeddings_project_key_label, want %s, its issue's", window.owner, labelled, window.project)
		}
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

// cutKeepsEventlessIssuePosts fails the test unless each side of the search of one project, the
// head's and main's (arms, cutSearchHolds), keeps of the posts on cutReadsEventlessIssue's issues,
// neither of which exists at the cut, what main's test keeps (cutMainMeaningBody): no window of the
// message, which main's inner join of the issue at the cut drops; none of the ask with no block,
// whose project main's coalesce(i.project_key, p.key) reads as null, with no issue at the cut and
// no document; a window of the ask whose block is in a document of the project searched, whose
// project that coalesce reads from the document; none of the ask whose block is in another
// project's document; and none of the other project's issue's ask, whose window is of that other
// project, so that neither side's walk reads it, though its block is in a document of the project
// searched. A fixture whose walks no longer reach these posts, or whose issues exist at the cut,
// would test nothing of them.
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
		for _, side := range []struct {
			name string
			rows []string
		}{{"the head's", arm.head.rows}, {"main's", arm.main.rows}} {
			kept := slices.ContainsFunc(side.rows, func(window string) bool { return cutWalkOwner(window) == post.owner })
			if kept != post.kept {
				t.Errorf("%s: the %s arm's walk on %s side keeps a window of %s on the issue %s, which does not exist at the cut: %t, want %t",
					label, post.kind, side.name, post.what, post.issue, kept, post.kept)
			}
		}
	}
}

// cutSearchBeforeFill is the search parameters names at cut, whose windows are embedded with
// identity, as the route sends it while the embeddings project_key fill runs
// (meaningStatementAtACut, filled false): searchAsOfMeaningQuery, whose walks read every project's
// windows, with $2 naming parameters' project, and main's cutMainMeaningQuery of
// meaningEveryProject with the same arguments. raw counts the windows of every project, which
// those walks read (cutWalkRawCounts, given no project).
func cutSearchBeforeFill(t *testing.T, database *store.Store, cut asof.Cut, identity string, parameters searchParameters) cutSearch {
	t.Helper()
	versions := store.TextVersions{Cut: cut.Time()}
	parameters.versions = &versions
	statement, _ := meaningStatementAtACut(parameters, false)
	live, err := asof.Bind(statement, cut)
	if err != nil {
		t.Fatalf("bind the head's statement of a search of %s before the fill to the cut: %v", parameters.project, err)
	}
	main, err := asof.Bind(cutMainMeaningQuery(versions, parameters.ranksFirstAtACut(), meaningEveryProject), cut)
	if err != nil {
		t.Fatalf("bind main's statement of a search of %s before the fill to the cut: %v", parameters.project, err)
	}
	args := searchMeaningQueryArguments(parameters, queryVector(), identity)
	search := cutSearch{name: "before_fill", query: url.Values{"q": {parameters.text}, "project": {parameters.project}},
		live: explaintest.Statement{SQL: live, Args: args}, main: explaintest.Statement{SQL: main, Args: args}}
	everyProject := slices.Clone(args)
	everyProject[cutArgProject] = ""
	search.raw = cutWalkRawCounts(t, database, cut, explaintest.Statement{SQL: live, Args: everyProject})
	return search
}

// cutOtherProjectAskMissing names the sides whose rows hold no window of row.otherAsk, of head and
// main, the rows of the ask arm's walk on each side of a search of the project searched before the
// fill (cutSearchBeforeFill): that ask, of an issue of another project that does not exist at the
// cut, with its block in a document of the project searched, main's test kept, its
// coalesce(i.project_key, p.key) reading the document's project with i null.
func cutOtherProjectAskMissing(head, main []string, row cutEventlessIssue) []string {
	owner := refs.ItemAsk.WindowOwnerKey(row.otherAsk)
	var missing []string
	for _, side := range []struct {
		name string
		rows []string
	}{{"the head's", head}, {"main's", main}} {
		if !slices.ContainsFunc(side.rows, func(window string) bool { return cutWalkOwner(window) == owner }) {
			missing = append(missing, side.name)
		}
	}
	return missing
}

// cutBeforeFillKeepsOtherProjectAsk holds the ask arm of search, a search of the project searched
// before the fill (cutSearchBeforeFill), to main's by rules 1 to 4 (cutWalkRules) and by rule 5 on
// its representative windows (cutStageProblems), and fails the test unless each side's walk keeps
// a window of row.otherAsk (cutOtherProjectAskMissing), label naming the case: the routed search
// takes the statement of one project once the fill is done, so cutSearchHolds cannot hold this
// statement, and this check reads the one arm it changes.
func cutBeforeFillKeepsOtherProjectAsk(t *testing.T, database *store.Store, search cutSearch, row cutEventlessIssue, label string) {
	t.Helper()
	arm := cutWalkArmOf(t, database, search.raw["ask"], search.live, search.main, "ask")
	for _, problem := range slices.Concat(cutWalkRules("ask", arm.limit, arm.head, arm.main),
		cutStageProblems(label+" before the fill, representative windows of the ask arm", arm.head.representativeRows(), arm.main.representativeRows())) {
		t.Errorf("%s before the fill: %s", label, problem.text)
	}
	for _, side := range cutOtherProjectAskMissing(arm.head.rows, arm.main.rows, row) {
		t.Errorf("%s before the fill: the ask arm's walk on %s side keeps no window of the ask %s of the issue %s of another project, which does not exist at the cut, whose block is in a document of the project searched",
			label, side, row.otherAsk, row.otherIssue)
	}
}

// cutControlBeforeFill plants, on a copy of search's head statement (cutSearchBeforeFill), the
// ask arm's item map put back to its project test before it kept an ask by its block's document:
// searchAsOfAsksOfEveryProject replaced, by its text, by the test of the ask's issue's present
// project, else its document's, alone. That map drops row.otherAsk, and the control fails the
// test unless cutOtherProjectAskMissing then finds the head's side missing it, label naming the
// case.
func cutControlBeforeFill(t *testing.T, database *store.Store, search cutSearch, row cutEventlessIssue, label string) {
	t.Helper()
	if count := strings.Count(search.live.SQL, searchAsOfAsksOfEveryProject); count != 1 {
		t.Fatalf("%s: the head's statement before the fill holds %d of the ask map's project test, want 1: the control has nothing to plant on", label, count)
	}
	planted := search.live
	planted.SQL = strings.Replace(planted.SQL, searchAsOfAsksOfEveryProject,
		searchOneProject.of("coalesce("+searchAsOfIssueProject("k.issue_key")+", "+searchAsOfAskDocumentProject+")"), 1)
	missing := cutOtherProjectAskMissing(cutWalkWindows(t, database, planted, "ask"), cutWalkWindows(t, database, search.main, "ask"), row)
	if !slices.Contains(missing, "the head's") {
		t.Errorf("%s: the control put the ask map before the fill back to its test of the issue's project alone, and the check found no window of the ask %s missing on the head's side (missing on %q)",
			label, row.otherAsk, missing)
		return
	}
	t.Logf("%s: the control put the ask map before the fill back to its test of the issue's project alone, and the check found the ask %s missing on the head's side", label, row.otherAsk)
}

// cutControlEventlessIssue plants, on a copy of search's head statement (search.live, the search
// of one project at cut), the ask and message arms' test that a post's issue exists at the cut
// (searchAsOfEntryIssueAtCut, one in each arm's searchAsOfPostWindows) replaced by true, by its
// text, as cutReadsMapControl plants its copy. The copy keeps the message on
// cutReadsEventlessIssue's issue, which main's inner join drops, and takes the present issue's
// project for that issue's ask with no block and its ask whose block is in another project's
// document, which main drops. It fails the test unless, in each of the two arms, the rules
// (cutWalkRules) or rule 5 on the arm's representative windows (cutStageProblems) find a problem
// on the copy, label naming the case.
func cutControlEventlessIssue(t *testing.T, database *store.Store, search cutSearch, cut asof.Cut, label string) {
	t.Helper()
	test := searchAsOfEntryIssueAtCut(searchAsOfLiteral(store.TextVersions{Cut: cut.Time()}))
	if count := strings.Count(search.live.SQL, test); count != 2 {
		t.Fatalf("%s: the head's statement holds %d of the post windows' test that the issue exists at the cut, want 2, one in the ask arm and one in the message arm: the control has nothing to plant on",
			label, count)
	}
	planted := search.live
	planted.SQL = strings.ReplaceAll(planted.SQL, test, "true")
	for _, kind := range []string{"ask", "message"} {
		arm := cutWalkArmOf(t, database, search.raw[kind], planted, search.main, kind)
		problems := slices.Concat(cutWalkRules(kind, arm.limit, arm.head, arm.main),
			cutStageProblems(label+" representative windows of the "+kind+" arm", arm.head.representativeRows(), arm.main.representativeRows()))
		if len(problems) == 0 {
			t.Errorf("%s: the control made the %s arm's test that a post's issue exists at the cut true, and neither the rules nor rule 5 found a problem", label, kind)
			continue
		}
		t.Logf("%s: the control made the %s arm's test that a post's issue exists at the cut true, and the checker found it: %s", label, kind, problems[0].text)
	}
}

// cutReadsCutNow answers a cut at the database's now, once the keyword table's fill has reached
// it, with tables, those the fixture wrote to since the last analyze of them, vacuumed and
// analyzed.
func cutReadsCutNow(t *testing.T, database *store.Store, tables ...string) asof.Cut {
	t.Helper()
	ctx := t.Context()
	var now time.Time
	if err := database.Pool.QueryRow(ctx, "select clock_timestamp()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	cut := asof.CutAt(now)
	fillTextVersionsPast(t, database, cut)
	for _, table := range tables {
		if _, err := database.Pool.Exec(ctx, "vacuum analyze public."+table); err != nil {
			t.Fatal(err)
		}
	}
	return cut
}

// cutReadsCostHolds holds each meaning arm's reads at the cut, atCut, to cutReadsBound times its
// reads at the present, now (cutReadsArmBlocks), and logs both with the case label names.
func cutReadsCostHolds(t *testing.T, now, atCut map[string]cutReadsArm, label string) {
	t.Helper()
	for _, kind := range searchIndexedKinds {
		current, past := now[searchMeaningArmKinds[kind]], atCut[searchMeaningArmKinds[kind]]
		if current.blocks == 0 || past.blocks == 0 {
			t.Errorf("READ COST: the %s arm has no measured reads (present %.0f, cut %.0f)", kind, current.blocks, past.blocks)
			continue
		}
		ratio := past.blocks / current.blocks
		t.Logf("READ COST %s arm=%s present=%.0f cut=%.0f ratio=%.3f bound=%v present_walk=%.0f cut_walk=%.0f checked=%.0f",
			label, kind, current.blocks, past.blocks, ratio, cutReadsBound, current.walk, past.walk, past.checked)
		if ratio > cutReadsBound {
			t.Errorf("READ COST: the %s arm reads %.3f times the present at the cut, over %v", kind, ratio, cutReadsBound)
			t.Logf("the %s arm at the cut, by scan:\n%s", kind, past.reads)
		}
	}
}
