package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

// scaleWindows is how many comment windows and how many document windows
// TestTheBinaryWalksAreThePlannersChoiceOnProductionShapedStatistics writes, and
// scaleDocuments how many documents the document windows belong to. A walk's pool
// (store.MeaningGraphPool) is a small share of a kind's windows in production, 2,000 of 1.06
// million comment windows; at 8,000 windows a kind, a pool of 2,000 was 42% of the larger
// project's 4,800, and the planner sorted that project's comment windows rather than walk the
// graph, so the corpus holds enough that the pool is under a fifth of it.
const (
	scaleWindows   = 24000
	scaleDocuments = 40
)

// On a database whose embeddings statistics are production's shape, the planner itself, under
// the settings a statement over the binary graphs runs with (searchMeaningScans[meaningWalkBinary])
// and with no setting that prices a plan out, walks the comment windows' binary graph and the
// document windows' binary graph for the two arms of each meaning statement of the present over the
// binary graphs: over every project, over one project, and joined, as a search filtered by an
// author runs it, and of the related-item check's joined statement, which a check naming a project
// runs until the project fill is done. The joined statements hold each window to the project and
// the filters by a probe below the walk's limit (searchMeaningWindowDocument,
// searchMeaningWindowComment), which keeps the walk ordered by the graph, where joins inside the
// walk lead the planner to sort every window of the kind. The shape is what production's
// statistics say of those kinds: every row of them embedded, under one model, and ANALYZEd, and
// thousands of them, each kind's windows split 60/40 between two projects, the larger being the
// project searched, and the document windows of real documents (their artifacts and
// document_search rows), as the document arm's probe reads them. A corpus whose rows mostly hold
// no vector gives the planner another shape, under which it sorts the kind's few vectors exactly.
//
// The control is the same statements explained with both binary graphs dropped: each walk then
// sorts its kind's rows by the binary key (a Sort under the walk's Limit), so the assertion reads
// the index the planner chose and not a shape a statement could only take one way.
func TestTheBinaryWalksAreThePlannersChoiceOnProductionShapedStatistics(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	ctx := context.Background()
	// The float graph of every kind's vectors is no part of either walk, and an insertion into it
	// is what writing the corpus would cost most; this database is the test's own.
	if _, err := database.Pool.Exec(ctx, "drop index embeddings_cosine"); err != nil {
		t.Fatal(err)
	}
	big := createInteractionIssue(t, handler, "PLANBIG", "The larger project's issue", "Body text.")
	small := createInteractionIssue(t, handler, "PLANSML", "The smaller project's issue", "Body text.")
	for n := range scaleDocuments {
		owner := big.Key
		if n%5 >= 3 {
			owner = small.Key
		}
		uploadSearchDocument(t, handler, owner, fmt.Sprintf("doc-%02d.md", n), fmt.Sprintf("Document %d of the plan corpus.\n", n))
	}
	// Each row's vector is random, drawn per row by a lateral select that reads the row (so it is
	// not computed once); 60% of each kind's windows are PLANBIG's.
	if _, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
		select 'comment_block', 'comment/' || gen_random_uuid()::text || '#b1', 'a comment window', md5(n::text), md5(n::text),
		       $1, v.vector, now(), array['b1'], case when n % 5 < 3 then 'PLANBIG' else 'PLANSML' end
		  from generate_series(1, $2) n
		 cross join lateral (select array_agg(random() - 0.5 + 0 * g + 0 * n)::vector(1536) as vector from generate_series(1, 1536) g) v
	`, embedder.Identity(), scaleWindows); err != nil {
		t.Fatalf("write the comment windows: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
		select 'document_block', d.id::text || '#w' || n, 'a document window', md5(d.id::text || n), md5(d.id::text || n),
		       $1, v.vector, now(), array['b1'], p.key
		  from artifacts d join projects p on p.key = d.project_key, generate_series(1, $2) n
		 cross join lateral (select array_agg(random() - 0.5 + 0 * g + 0 * n)::vector(1536) as vector from generate_series(1, 1536) g) v
		 where d.kind = 'doc' and p.key in ('PLANBIG', 'PLANSML') and exists (select from document_search ds where ds.artifact_id = d.id)
	`, embedder.Identity(), scaleWindows/scaleDocuments); err != nil {
		t.Fatalf("write the document windows: %v", err)
	}
	var embedded, nulls, models int
	if err := database.Pool.QueryRow(ctx, `select count(*) filter (where embedding is not null), count(*) filter (where embedding is null),
		count(distinct model) from embeddings where kind in ('comment_block', 'document_block')`).Scan(&embedded, &nulls, &models); err != nil {
		t.Fatal(err)
	}
	if embedded < 2*scaleWindows || nulls != 0 || models != 1 {
		t.Fatalf("the corpus holds %d embedded and %d null comment and document windows under %d models; want %d or more, none and one",
			embedded, nulls, models, 2*scaleWindows)
	}
	if _, err := database.Pool.Exec(ctx, "analyze embeddings, artifacts, document_search, projects, issues, comments"); err != nil {
		t.Fatal(err)
	}
	recordEmbeddingProjectKeyFill(t, database, true)

	statements := searchKinds(0).statements()
	binary := &statements.meaning[meaningWalkBinary]
	type row struct {
		name, statement, project, author string
		related, joined                  bool
	}
	rows := []row{
		{name: "every project", statement: binary.meaningEvery},
		{name: "one project", statement: binary.meaningScoped, project: "PLANBIG"},
		{name: "one project, by one author", statement: binary.meaningJoined, project: "PLANBIG", author: "alice", joined: true},
		{name: "the related-item check, joined", statement: relatedMeaningStatements[meaningWalkBinary].joined.plain, project: "PLANBIG", related: true, joined: true},
	}
	// owners is the table a joined walk's probe reads each window's owner from, for each kind.
	owners := map[string]string{"comment": "comments", "document": "artifacts"}
	// The statement's own plan alone, bound as runMeaningSearch binds it (presentMeaningArguments),
	// or as relatedSearch binds the related-item check's: meaningPlanOf also holds the reads of
	// search_items to their indexes, which a planner left to its costs does not take on the few
	// rows this corpus writes there.
	explain := func(t *testing.T, row row) (planNode, []byte) {
		t.Helper()
		arguments := slices.Concat(
			[]any{"'index'", row.project, suggestionSearchDepth, "index", headlineOptions, 0, contracts.SearchKindDepth, searchFusionK},
			[]any{embed.Literal(queryVector()), searchMeaningFloor, embedder.Identity()},
			[]any{[]string{"index"}, []float64{2.5}}, documentSearchSeen())
		if !row.related {
			parameters := searchParameters{text: "index test", project: row.project, author: row.author, limit: searchDefaultLimit}
			arguments = presentMeaningArguments(t, ctx, database, parameters, queryVector(), embedder.Identity())
		}
		return planTreeOf(t, database, row.statement, arguments, searchMeaningScans[meaningWalkBinary]...)
	}
	walkOf := func(t *testing.T, root planNode, planJSON []byte, kind string) (*planNode, string) {
		t.Helper()
		walk := root.find(func(node planNode) bool { return node.SubplanName == "CTE meaning_"+kind+"_walk" })
		if walk == nil {
			t.Fatalf("the plan has no CTE meaning_%s_walk:\n%s", kind, planString(t, planJSON))
		}
		described, err := json.MarshalIndent(walk, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		return walk, string(described)
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			root, planJSON := explain(t, row)
			for _, kind := range []string{"comment", "document"} {
				walk, described := walkOf(t, root, planJSON, kind)
				index := searchMeaningArmIndexes[kind]
				path := walk.pathTo(func(node planNode) bool { return node.IndexName == index })
				if path == nil || path[len(path)-1].NodeType != "Index Scan" {
					t.Errorf("the %s walk reads no Index Scan of %s, so the planner did not choose the binary graph:\n%s", kind, index, described)
					continue
				}
				for _, node := range path {
					if node.NodeType == "Sort" || node.NodeType == "Incremental Sort" {
						t.Errorf("a %s stands between the %s walk's scan of %s and its limit:\n%s", node.NodeType, kind, index, described)
					}
				}
				t.Logf("%s, the %s walk: %s", row.name, kind, strings.Join(nodeTypes(path), " > "))
				if !row.joined {
					continue
				}
				// Under a joined scope a short walk's exact sort reads the arm's joins, and no probe
				// of the window's owner, which would run once for each window of the kind
				// (searchMeaningDocumentArm).
				exact := exactSortOf(root, kind)
				if exact == nil {
					t.Fatalf("the plan has no exact sort beside the %s walk's rescored windows:\n%s", kind, planString(t, planJSON))
				}
				probe := exact.find(func(node planNode) bool {
					return strings.HasPrefix(node.SubplanName, "SubPlan") &&
						node.find(func(inner planNode) bool { return inner.Relation == owners[kind] }) != nil
				})
				joined := exact.find(func(node planNode) bool { return node.Relation == owners[kind] }) != nil
				if probe != nil || !joined {
					read := "no read"
					if probe != nil {
						read = probe.SubplanName + ", a probe for each window"
					}
					t.Errorf("the %s walk's exact sort reads %s by %s; want the arm's joins:\n%s", kind, owners[kind], read, planString(t, planJSON))
				}
			}
		})
	}
	dropMeaningGraphs(t, database)
	for _, row := range rows {
		t.Run(row.name+", the control with no binary graph", func(t *testing.T) {
			root, planJSON := explain(t, row)
			for _, kind := range []string{"comment", "document"} {
				walk, described := walkOf(t, root, planJSON, kind)
				sort := walk.find(func(node planNode) bool { return node.NodeType == "Sort" })
				if sort == nil || !strings.Contains(string(planJSON), "binary_quantize") {
					t.Fatalf("the control's %s walk holds no Sort by the binary key, so the assertion above could not fail:\n%s", kind, described)
				}
				t.Logf("%s, the control's %s walk sorts: %s", row.name, kind, sort.NodeType)
			}
		})
	}
}

// nodeTypes is each node's type, in order.
func nodeTypes(nodes []planNode) []string {
	types := make([]string, len(nodes))
	for at, node := range nodes {
		types[at] = node.NodeType
	}
	return types
}

// exactSortOf is the exact sort of kind's binary walk in the plan under root
// (searchMeaningShortWalk): the branch of the Append nearest above the scan of the walk's rescored
// windows, meaning_<kind>_rescored, that does not read them; nil where the plan holds no such
// Append.
func exactSortOf(root planNode, kind string) *planNode {
	rescored := func(node planNode) bool {
		return node.NodeType == "CTE Scan" && node.CTEName == "meaning_"+kind+"_rescored"
	}
	path := root.pathTo(rescored)
	for at := len(path) - 2; at >= 0; at-- {
		if path[at].NodeType != "Append" {
			continue
		}
		for branch := range path[at].Plans {
			if path[at].Plans[branch].find(rescored) == nil {
				return &path[at].Plans[branch]
			}
		}
	}
	return nil
}
