package refs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The read of the links set on purpose stays fast on an issue that thousands of comments mention: it
// passes over none of those mentions, and over no link set on purpose to another issue.
func TestTheLinksSetOnPurposeAreReadWithoutPassingOverAMention(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedReferencesShape(t, database.Pool, "SHAPE-1", 1, referencesShape{
		name: "an issue that thousands of comments mention", documents: 20, documentBlocks: 5, comments: 1000, commentBlocks: 2,
		asks: 5, messages: 5, citingComments: 4000, citingDocuments: 10, citingDocumentBlocks: 2, nearIssues: 50,
	})
	for _, seed := range []string{
		`insert into refs (from_kind, from_id, to_kind, to_id, kind)
			select 'comment', c.id::text, 'issue', 'NEAR-' || (row_number() over () % 50 + 1), 'serves' from comments c where c.body like 'Background comment%' limit 3000`,
		`insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
			select b.comment_id, b.block_id, b.node_id, r.to_kind, r.to_id, r.kind
			from refs r join comment_blocks b on b.comment_id::text = r.from_id and b.block_id = 'b0' where r.kind = 'serves'`,
	} {
		if _, err := database.Pool.Exec(ctx, seed); err != nil {
			t.Fatal(err)
		}
	}
	refstest.CopyTextLinks(t, ctx, database.Pool)
	if _, err := database.Pool.Exec(ctx, `analyze text_links`); err != nil {
		t.Fatal(err)
	}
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
				if node.Relation == TextLinksCopy {
					passed += node.RowsRemovedByFilter * node.Loops
					reads = append(reads, fmt.Sprintf("%s, %.0f rows passed over", node, node.RowsRemovedByFilter*node.Loops))
				}
			}
			if len(reads) == 0 || passed > 0 {
				t.Errorf("under %s, statement %d passes over %.0f links that are mentions or end at other issues:\n%s", mode, way+1, passed, strings.Join(reads, "\n"))
			}
		}
	}
}
