//go:build testhooks

package docs

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

// A version whose index waits for the pass states a new decision by its node alone, with no row and no text, and the
// issue lists its decisions by the node's supertag.
func TestABatchOfAnOlderVersionLeavesTheDecisionWrittenSince(t *testing.T) {
	t.Parallel()
	database, service := batchService(t)
	service.blockBatchSize = 1
	for _, retype := range []struct{ typ, markdown string }{
		{refs.DecisionSupertag, ":::decision{}\nIt is one now.\n:::"},
		{refs.ReadingSupertag, "::::decision{#around}\nWe chose it.\n\n:::reading{}\nIt is one now.\n:::\n::::"},
	} {
		typ := retype.typ
		d := newBatchedDocument(t, database, service, "since-"+typ, "One.\n\nTwo.\n\nThree.\n\nFour.\n")
		retyped, batches := "", 0
		supertag := func() (stands string) {
			if err := database.Pool.QueryRow(context.Background(), `select supertag from graph_nodes where kind = $1 and id = $2 and state <> $3`,
				refs.BlockNodeKind, graphstore.ArtifactRefKey("CORE-1", "CORE", "", "since-"+typ)+"#"+retyped, graphstore.StateGone).Scan(&stands); err != nil {
				t.Fatalf("read the node of the %s %s: %v", typ, retyped, err)
			}
			return stands
		}
		d.between = func() error {
			if retyped != "" {
				batches++
				if stands := supertag(); stands != typ {
					t.Errorf("batch %d of the version before it made the %s a %q", batches, typ, stands)
				}
				return nil
			}
			rows, err := database.Pool.Query(context.Background(), `select block_id from document_blocks where artifact_id = $1`, d.id)
			if err != nil {
				return err
			}
			written, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			d.edit(t, func(tree *pmdoc.Node) *pmdoc.Node {
				for position, node := range tree.Children {
					if !slices.Contains(written, node.ID()) {
						retyped = node.ID()
						tree.Children[position] = parsedNodes(t, retype.markdown)[0]
						block := tree.Children[position]
						for block.Type != typ {
							block = block.Children[len(block.Children)-1]
						}
						block.SetID(retyped)
						break
					}
				}
				return tree
			})
			if stands := supertag(); stands != typ {
				t.Fatalf("the edit left the block %s a %q, not a %s: this test proves nothing", retyped, stands, typ)
			}
			return nil
		}
		if indexed, err := d.run(context.Background(), time.Minute); err != nil || !indexed {
			t.Fatalf("the pass that the %s overtook answered indexed=%t (%v), want the document indexed", typ, indexed, err)
		}
		if batches == 0 {
			t.Fatalf("no batch of the version before the %s followed it: this test proves nothing", typ)
		}
		d.requireIndexed(t, "the pass that the "+typ+" overtook")
		if stands := supertag(); stands != typ {
			t.Errorf("the pass left the %s a %q", typ, stands)
		}
	}
}
