package api

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// searchFloatIndexes are the float HNSW indexes migrations 20261208053144 to 20261208053147 drop.
var searchFloatIndexes = []string{"embeddings_cosine", "embeddings_cosine_issue", "embeddings_cosine_ask_part", "embeddings_cosine_message_block"}

// TestNoSearchAtACutPlanNamesAFloatIndex holds the drops of the float HNSW indexes to the one
// condition they need: no statement of a search at a past time reads them. It builds the four
// indexes again in its own database, as each migration that created them wrote it, and explains
// both statements of a search at a cut, every project and one project, under the settings a
// search at a cut runs with and with every sort priced out, so the planner takes any index that
// serves the statement's order. A plan that names a float index is a search at a past time that,
// once the drops deploy, sorts every vector of a kind instead. Two controls keep the check from
// passing blind: a plain order by cosine distance must still name a float index, which shows the
// indexes stand and the planner reads them, and the meaning statement of a search of the present
// must name none, which shows the check does not refuse every meaning statement.
func TestNoSearchAtACutPlanNamesAFloatIndex(t *testing.T) {
	t.Parallel()
	const title, spec = "A title to embed for the float index check", "Body text."
	embedder := &fakeEmbedder{vectors: map[string][]float32{issueEmbeddingText(title, spec): angledVector(0.9, 2)}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	createInteractionIssue(t, handler, "FLOAT", title, spec)
	processAllPending(t, database, embedder)
	for _, index := range searchFloatIndexes {
		if _, err := database.Pool.Exec(t.Context(), asOfMigrationIndex(t, index)); err != nil {
			t.Fatalf("build %s again: %v", index, err)
		}
	}
	pressure := append(slices.Clone(searchMeaningScanAtACut), "set local enable_seqscan = off", "set local enable_sort = off")
	floatIndexes := func(statement explaintest.Statement, settings []string, what string) []string {
		t.Helper()
		var named []string
		for _, node := range explaintest.Nodes(t, explainSearch(t, database, statement, settings, "costs off", what, 1)) {
			if strings.HasPrefix(node.Index, "embeddings_cosine") && !slices.Contains(named, node.Index) {
				named = append(named, node.Index)
			}
		}
		return named
	}

	control := explaintest.Statement{
		SQL:  `select id from embeddings where kind = 'issue' and embedding is not null order by embedding <=> $1::vector limit 1`,
		Args: []any{embed.Literal(queryVector())},
	}
	if named := floatIndexes(control, pressure, "a plain order by cosine distance"); len(named) == 0 {
		t.Fatal("a plain order by cosine distance names no float index, so the float indexes do not stand and this check would pass blind")
	}
	present := explaintest.Statement{SQL: searchQueryMeaning, Args: searchMeaningQueryArguments(
		searchParameters{text: "float index check", limit: searchDefaultLimit}, queryVector(), embedder.Identity())}
	if named := floatIndexes(present, append(slices.Clone(searchMeaningScan), "set local enable_seqscan = off", "set local enable_sort = off"),
		"the meaning statement of a search of the present"); len(named) != 0 {
		t.Fatalf("the meaning statement of a search of the present names %v, so this check refuses every meaning statement", named)
	}

	cut := asof.CutAt(time.Now())
	for _, scope := range []struct {
		name      string
		statement string
		project   string
	}{
		{"every project", searchAsOfMeaningQuery(store.TextVersions{Cut: cut.Time()}, true, 0), ""},
		{"one project", searchAsOfMeaningScopedQuery(store.TextVersions{Cut: cut.Time()}, true, 0), "FLOAT"},
	} {
		bound, err := asof.Bind(scope.statement, cut)
		if err != nil {
			t.Fatal(err)
		}
		statement := explaintest.Statement{SQL: bound, Args: searchMeaningQueryArguments(
			searchParameters{text: "float index check", project: scope.project, limit: searchDefaultLimit}, queryVector(), embedder.Identity())}
		if named := floatIndexes(statement, pressure, "the statement of a search of "+scope.name+" at a cut"); len(named) != 0 {
			t.Errorf("the statement of a search of %s at a cut names %v: without them it sorts every vector of a kind, so the drops cannot deploy", scope.name, named)
		}
	}
}
