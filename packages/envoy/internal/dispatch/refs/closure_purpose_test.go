package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The read of the links set on purpose stays fast on an issue that thousands of comments mention: it
// passes over none of those mentions.
func TestTheLinksSetOnPurposeAreReadWithoutPassingOverAMention(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedReferencesShape(t, database.Pool, "SHAPE-1", 1, referencesShape{
		name: "an issue that thousands of comments mention", documents: 20, documentBlocks: 5, comments: 1000, commentBlocks: 2,
		asks: 5, messages: 5, citingComments: 4000, citingDocuments: 10, citingDocumentBlocks: 2, nearIssues: 50,
	})
	recorder := &statementRecorder{Queryer: database.Pool}
	if _, _, err := ClosureDeliberate(ctx, recorder, model.ServerReader, "SHAPE-1", func(string) bool { return true }, text.Origins{}); err != nil {
		t.Fatal(err)
	}
	for way, sent := range recorder.statements[:2] {
		statement := explaintest.Statement{SQL: sent.sql, Args: sent.args}
		for _, mode := range explaintest.PlanCacheModes {
			var reads []string
			passed := 0.0
			for _, node := range explaintest.Nodes(t, explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json")) {
				if slices.Contains([]string{"refs", "comment_block_refs"}, node.Relation) {
					passed += node.RowsRemovedByFilter * node.Loops
					reads = append(reads, fmt.Sprintf("%s, %.0f rows passed over", node, node.RowsRemovedByFilter*node.Loops))
				}
			}
			if len(reads) == 0 || passed > 0 {
				t.Errorf("under %s, statement %d passes over %.0f links that are mentions:\n%s", mode, way+1, passed, strings.Join(reads, "\n"))
			}
		}
	}
}
