package api

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// crowdOneItemsDistinctWindows writes rows windows of the item owner names, of project, straight
// into embeddings as crowdOneItemsWindows does, but each at a vector of its own on its own axis
// from axis on, the first at cosine near to the query and each a hair farther than the one before:
// an HNSW graph of one repeated vector can end a walk before its limit (searchMeaningScan's
// iterative_scan note), and these tests are of the limit.
func crowdOneItemsDistinctWindows(t *testing.T, database *store.Store, embedder embed.Embedder, kind, owner, project string, rows, axis int, near float64) {
	t.Helper()
	vectors := make([]string, rows)
	for n := range vectors {
		vectors[n] = embed.Literal(angledVector(near-float64(n)*0.0001, axis+n))
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
		select $4, $3 || '#c' || n, 'another window of one item', md5(n::text), md5(n::text), $1, v::vector, now(), array['b1'], $2
		from unnest($5::text[]) with ordinality as w(v, n)
	`, embedder.Identity(), project, owner, searchMeaningArmKinds[kind], vectors); err != nil {
		t.Fatalf("write %d windows of %s %s: %v", rows, kind, owner, err)
	}
}

// TestThePresentsAskAndMessageWalksStopAtTheirDepthUnderTheirScanBound holds the meaning statement
// of the present to the walk its cold read is sized by (searchMeaningWalkWindows,
// searchMeaningWalkScan): the transaction a search of the present opens carries the walk's
// ef_search and its max_scan_tuples, and with more qualifying windows than the depth the ask and
// message walks each take the depth and no more. A walk of searchWindowCandidates windows read
// about 16,000 pages of the recipe's fixture cold and ran the statement past its bound.
func TestThePresentsAskAndMessageWalksStopAtTheirDepthUnderTheirScanBound(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{"wibbleflorp": queryVector()}}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "WALK", "Walked windows", "Body text.")
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "A message of many windows."}, "alice")
	ask := createIssueAsk(t, handler, issue.Key, "A question of many windows?")
	processAllPending(t, database, embedder)
	windows := searchMeaningWalkWindows + 50
	crowdOneItemsDistinctWindows(t, database, embedder, "message", refs.ItemMessage.WindowOwnerKey(message.ID), "WALK", windows, 10, 0.9)
	crowdOneItemsDistinctWindows(t, database, embedder, "ask", refs.ItemAsk.WindowOwnerKey(ask), "WALK", windows, 10+windows, 0.9)
	recordEmbeddingProjectKeyFill(t, database, true)

	ctx := context.Background()
	parameters := searchParameters{text: "wibbleflorp", limit: searchDefaultLimit, viewer: everyProjectViewer}
	arguments := presentMeaningArguments(t, ctx, database, parameters, queryVector(), embedder.Identity())
	var efSearch, maxScanTuples string
	var raw []byte
	if err := directServer(deps).beginMeaningRead(ctx, parameters, searchStatementBound, func(ctx context.Context, tx pgx.Tx, _ time.Time) error {
		if err := tx.QueryRow(ctx, `select current_setting('hnsw.ef_search'), current_setting('hnsw.max_scan_tuples')`).Scan(&efSearch, &maxScanTuples); err != nil {
			return fmt.Errorf("read the walk's settings: %w", err)
		}
		// readBM25 resets the bm25 read's plan settings before the statement runs.
		if _, err := tx.Exec(ctx, searchBM25ReadPlanReset); err != nil {
			return fmt.Errorf("reset the bm25 read's plan settings: %w", err)
		}
		return tx.QueryRow(ctx, "explain (analyze, format json) "+parameters.kinds.statements().meaningEvery, arguments...).Scan(&raw)
	}); err != nil {
		t.Fatalf("explain the present's meaning statement in its scan: %v", err)
	}
	if efSearch != strconv.Itoa(searchMeaningWalkSearch) || maxScanTuples != strconv.Itoa(searchMeaningWalkTuples) {
		t.Fatalf("hnsw.ef_search = %s and hnsw.max_scan_tuples = %s in the present's meaning transaction, want %d and %d",
			efSearch, maxScanTuples, searchMeaningWalkSearch, searchMeaningWalkTuples)
	}
	nodes := explaintest.Nodes(t, explaintest.OnePlan(t, raw))
	for _, walk := range []string{"CTE meaning_ask_walk", "CTE meaning_message_walk"} {
		found := false
		for _, node := range nodes {
			if node.SubplanName != walk {
				continue
			}
			found = true
			if node.Rows != float64(searchMeaningWalkWindows) {
				t.Errorf("%s took %g of the %d windows that qualify, want its depth, %d", walk, node.Rows, windows, searchMeaningWalkWindows)
			}
		}
		if !found {
			t.Errorf("the plan has no node for %s:\n%s", walk, raw)
		}
	}
}

// TestAReaderOfOneProjectFindsItsMessagesPastAnotherProjectsNearerWindows holds a filtered
// reader's page full under the present's shallower walk: carol, a restricted member, reads MINE
// alone, and LOUD holds one window more than the message walk takes, every one nearer the query
// than MINE's three messages. The walk tests each window's project label and its message's
// project and visibility inside its limit, so pgvector's iterative scan walks on past LOUD's
// windows, within max_scan_tuples (searchMeaningWalkScan), and the page holds MINE's messages. A
// walk that tested them above its limit would fill it with LOUD's windows and answer carol with
// none of hers.
func TestAReaderOfOneProjectFindsItsMessagesPastAnotherProjectsNearerWindows(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{"wibbleflorp": queryVector()}}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
	loud := createInteractionIssue(t, handler, "LOUD", "Another project's issue", "Body text.")
	mine := createInteractionIssue(t, handler, "MINE", "This project's issue", "Body text.")
	own := make([]string, 0, 3)
	for index := range cap(own) {
		message := createIssueMessage(t, handler, mine.Key,
			map[string]any{"body": fmt.Sprintf("Message %d the reader wants back.", index)}, "alice")
		own = append(own, message.ID)
		embedWindowsAs(t, database, embedder, "message_block", "message/"+message.ID, angledVector(0.5, 2+index))
	}
	crowd := createIssueMessage(t, handler, loud.Key, map[string]any{"body": "A message of another project."}, "alice")
	processAllPending(t, database, embedder)
	crowdOneItemsDistinctWindows(t, database, embedder, "message", refs.ItemMessage.WindowOwnerKey(crowd.ID), "LOUD", searchMeaningWalkWindows+1, 10, 0.9)
	recordEmbeddingProjectKeyFill(t, database, true)
	const carol = "carol@example.com"
	seedMember(t, database, deps, carol, "restricted", "MINE")

	// The control: alice reads LOUD, and LOUD's crowd is her nearest message.
	requireNoKeywordHit(t, handler, "q=wibbleflorp")
	searchHit(t, searchResponse(t, handler, "q=wibbleflorp"), "message", crowd.ID)

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search?q=wibbleflorp", nil, carol)
	if response.Code != http.StatusOK {
		t.Fatalf("search as carol: status=%d body=%s", response.Code, response.Body.String())
	}
	page := decodeBody[displaymodel.SearchResponse](t, response)
	if page.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty", page.Degraded)
	}
	for _, id := range own {
		if searchResultOf(page, "message", id) == nil {
			t.Errorf("carol's search lacks MINE's message %s behind LOUD's %d nearer windows: %+v", id, searchMeaningWalkWindows+1, page.Results)
		}
	}
}

// TestAWalkItsScanBoundCutsShortSortsNoScopePastItsCap holds the present's message arm within its
// bound for a reader who sees few of a kind's windows: LOUD holds more windows than
// max_scan_tuples (searchMeaningWalkTuples), every one nearer the query than any of MINE's, and
// MINE more than searchMeaningExactScope, so a reader of MINE alone walks the bound out on LOUD's
// windows and comes back short. The arm then keeps that short walk: a scope of more rows than
// searchMeaningExactScope is none it sorts exactly (searchMeaningCandidates' bounded check), since
// such a sort reads every qualifying vector, which on a corpus of production's size is the whole of
// a project's windows cold. The plan is the HNSW walk's (enable_seqscan and enable_sort off, as the
// plan tests of this package read theirs), so the bound is what ends it. The count that gates the
// exact sort reads its scope once: a count written under NOT BETWEEN runs once for each bound.
func TestAWalkItsScanBoundCutsShortSortsNoScopePastItsCap(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{"wibbleflorp": queryVector()}}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
	loud := createInteractionIssue(t, handler, "LOUD", "Another project's issue", "Body text.")
	mine := createInteractionIssue(t, handler, "MINE", "This project's issue", "Body text.")
	crowd := createIssueMessage(t, handler, loud.Key, map[string]any{"body": "A message of another project."}, "alice")
	own := createIssueMessage(t, handler, mine.Key, map[string]any{"body": "A message of this project."}, "alice")
	processAllPending(t, database, embedder)
	crowded := searchMeaningWalkTuples + 100
	crowdOneItemsDistinctWindows(t, database, embedder, "message", refs.ItemMessage.WindowOwnerKey(crowd.ID), "LOUD", crowded, 10, 0.9)
	// MINE's windows take LOUD's axes at a cosine of their own, so every vector is still distinct
	// and the two crowds fit in the vector's 1,536 dimensions.
	crowdOneItemsDistinctWindows(t, database, embedder, "message", refs.ItemMessage.WindowOwnerKey(own.ID), "MINE", searchMeaningExactScope+50, 10, 0.5)
	recordEmbeddingProjectKeyFill(t, database, true)
	if _, err := database.Pool.Exec(context.Background(), "analyze embeddings"); err != nil {
		t.Fatalf("analyze embeddings: %v", err)
	}

	ctx := context.Background()
	parameters := searchParameters{text: "wibbleflorp", limit: searchDefaultLimit, kinds: searchNoKind &^ (1 << searchMessageKind),
		viewer: model.Viewer{Restricted: true, Sees: []string{"MINE"}}}
	arguments := presentMeaningArguments(t, ctx, database, parameters, queryVector(), embedder.Identity())
	var raw []byte
	if err := directServer(deps).beginMeaningRead(ctx, parameters, searchStatementBound, func(ctx context.Context, tx pgx.Tx, _ time.Time) error {
		for _, setting := range []string{searchBM25ReadPlanReset, "set local enable_seqscan = off", "set local enable_sort = off"} {
			if _, err := tx.Exec(ctx, setting); err != nil {
				return fmt.Errorf("%s: %w", setting, err)
			}
		}
		return tx.QueryRow(ctx, "explain (analyze, format json) "+parameters.kinds.statements().meaningEvery, arguments...).Scan(&raw)
	}); err != nil {
		t.Fatalf("explain the present's meaning statement in its scan: %v", err)
	}
	nodes := explaintest.Nodes(t, explaintest.OnePlan(t, raw))
	inWalk := map[int]bool{}
	walked := -1.0
	for at, node := range nodes {
		if node.SubplanName == "CTE meaning_message_walk" {
			walked = node.Rows
			for _, child := range explaintest.Subtree(nodes, at) {
				inWalk[child] = true
			}
		}
	}
	if walked < 0 || walked >= searchMeaningWalkWindows {
		t.Fatalf("the message walk took %g windows, want fewer than its depth %d, cut short by max_scan_tuples %d on LOUD's %d nearer windows:\n%s",
			walked, searchMeaningWalkWindows, searchMeaningWalkTuples, crowded, raw)
	}
	for at, node := range nodes {
		if !inWalk[at] && node.Index == searchMeaningArmIndexes["message"] && node.Loops > 0 {
			t.Fatalf("a second walk of %s ran outside the message walk: %s", node.Index, node.String())
		}
		// The bounded check counts at most one qualifying window past searchMeaningExactScope.
		if !inWalk[at] && node.Relation == "embeddings" && node.Loops > 0 && node.Rows > searchMeaningExactScope+1 {
			t.Errorf("the message arm read %g of MINE's %d windows past its walk, an exact sort of a scope past its cap %d: %s",
				node.Rows, searchMeaningExactScope+50, searchMeaningExactScope, node.String())
		}
	}
	counts := 0
	for at, node := range nodes {
		if node.SubplanName != "CTE meaning_message_walk_full" {
			continue
		}
		for _, child := range explaintest.Subtree(nodes, at) {
			if nodes[child].Relation == "embeddings" && nodes[child].Loops > 0 {
				counts++
			}
		}
	}
	if counts != 1 {
		t.Errorf("the message arm's exact-scope count read embeddings %d times, want once:\n%s", counts, raw)
	}
}

// TestAWindowWhoseProjectMovedIsCountedButNeverShown holds a window arm's exact-scope count to the
// gate it is (searchMeaningArms' windowCount): it leaves out the joined access test, so a window
// whose label carol may read but whose message's project she may not is counted, and neither the
// exact sort nor the walk shows it. OTHER's message holds one window labelled MINE, as the window
// of an issue that moved projects is. LOUD's windows, nearer than any other, end carol's walk at
// its scan bound with none of hers (as in TestAWalkItsScanBoundCutsShortSortsNoScopePastItsCap).
// With one window fewer than searchMeaningExactScope readable, the count with OTHER's window is the
// cap, and the exact sort runs; with the cap readable, the count with OTHER's window passes it, and
// the short walk stands. A count that kept the access test would find the cap there and sort.
func TestAWindowWhoseProjectMovedIsCountedButNeverShown(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{"wibbleflorp": queryVector()}}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
	loud := createInteractionIssue(t, handler, "LOUD", "Another project's issue", "Body text.")
	mine := createInteractionIssue(t, handler, "MINE", "This project's issue", "Body text.")
	other := createInteractionIssue(t, handler, "OTHER", "A third project's issue", "Body text.")
	crowd := createIssueMessage(t, handler, loud.Key, map[string]any{"body": "A message of another project."}, "alice")
	own := createIssueMessage(t, handler, mine.Key, map[string]any{"body": "A message of this project."}, "alice")
	last := createIssueMessage(t, handler, mine.Key, map[string]any{"body": "One more message of this project."}, "alice")
	moved := createIssueMessage(t, handler, other.Key, map[string]any{"body": "A message whose issue left MINE."}, "alice")
	processAllPending(t, database, embedder)
	recordEmbeddingProjectKeyFill(t, database, true)
	ctx := context.Background()
	var readable int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings where kind = 'message_block' and project_key = 'MINE' and embedding is not null`).Scan(&readable); err != nil {
		t.Fatalf("count MINE's windows: %v", err)
	}
	crowdOneItemsDistinctWindows(t, database, embedder, "message", refs.ItemMessage.WindowOwnerKey(crowd.ID), "LOUD", searchMeaningWalkTuples+100, 10, 0.9)
	crowdOneItemsDistinctWindows(t, database, embedder, "message", refs.ItemMessage.WindowOwnerKey(own.ID), "MINE", searchMeaningExactScope-1-readable, 10, 0.5)
	crowdOneItemsDistinctWindows(t, database, embedder, "message", refs.ItemMessage.WindowOwnerKey(moved.ID), "MINE", 1, 10, 0.7)
	if _, err := database.Pool.Exec(ctx, "analyze embeddings"); err != nil {
		t.Fatalf("analyze embeddings: %v", err)
	}
	const carol = "carol@example.com"
	seedMember(t, database, deps, carol, "restricted", "MINE")

	parameters := searchParameters{text: "wibbleflorp", limit: searchDefaultLimit, kinds: searchNoKind &^ (1 << searchMessageKind),
		viewer: model.Viewer{Restricted: true, Sees: []string{"MINE"}}}
	exactSortRan := func() bool {
		arguments := presentMeaningArguments(t, ctx, database, parameters, queryVector(), embedder.Identity())
		var raw []byte
		if err := directServer(deps).beginMeaningRead(ctx, parameters, searchStatementBound, func(ctx context.Context, tx pgx.Tx, _ time.Time) error {
			for _, setting := range []string{searchBM25ReadPlanReset, "set local enable_seqscan = off", "set local enable_sort = off"} {
				if _, err := tx.Exec(ctx, setting); err != nil {
					return fmt.Errorf("%s: %w", setting, err)
				}
			}
			return tx.QueryRow(ctx, "explain (analyze, format json) "+parameters.kinds.statements().meaningEvery, arguments...).Scan(&raw)
		}); err != nil {
			t.Fatalf("explain carol's message arm: %v", err)
		}
		// The exact sort's scan runs under a one-time filter on the gate, so its subquery runs
		// either way and scores rows only where the gate opened it.
		for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, raw)) {
			if node.Alias == "scored" && node.Rows > 0 {
				return true
			}
		}
		return false
	}
	requireHidden := func(path string) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search?q=wibbleflorp", nil, carol)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: search as carol: status=%d body=%s", path, response.Code, response.Body.String())
		}
		if page := decodeBody[displaymodel.SearchResponse](t, response); searchResultOf(page, "message", moved.ID) != nil {
			t.Errorf("%s: carol's search shows OTHER's message %s: %+v", path, moved.ID, page.Results)
		}
	}

	if !exactSortRan() {
		t.Errorf("with %d of MINE's windows and OTHER's labelled MINE, carol's short walk was kept, want the exact sort of a scope of the cap %d",
			searchMeaningExactScope-1, searchMeaningExactScope)
	}
	requireHidden("the exact sort")
	crowdOneItemsDistinctWindows(t, database, embedder, "message", refs.ItemMessage.WindowOwnerKey(last.ID), "MINE", 1, 10, 0.4)
	if exactSortRan() {
		t.Errorf("with %d of MINE's windows and OTHER's labelled MINE, carol's exact sort ran, want the short walk kept: the count passes the cap %d",
			searchMeaningExactScope, searchMeaningExactScope)
	}
	requireHidden("the walk")
}
