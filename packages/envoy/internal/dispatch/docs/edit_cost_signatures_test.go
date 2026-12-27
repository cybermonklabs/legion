package docs

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func refuseTreeBlockPointers(ctx context.Context, tx pgx.Tx, artifactID string, tree, prior *pmdoc.Node, offsets []pmdoc.BlockOffset) error {
	return refuseBlockPointers(ctx, tx, artifactID, pmdoc.WholeDocument(tree), pmdoc.WholeDocument(prior), offsets)
}

func currentStorableVersionTree(tx pgx.Tx, artifactID string, tree *pmdoc.Node) (*pmdoc.Node, error) {
	return storableVersionTree(withSchemaContext(context.Background(), pmdoc.CurrentSchemaContext()), tx, artifactID, tree)
}
