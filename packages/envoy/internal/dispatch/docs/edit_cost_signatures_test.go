package docs

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func refuseTreeBlockPointers(ctx context.Context, tx pgx.Tx, artifactID string, tree, prior *pmdoc.Node, offsets []pmdoc.BlockOffset) error {
	return refuseBlockPointers(ctx, tx, artifactID, pmdoc.WholeDocument(tree), pmdoc.WholeDocument(prior), offsets, pmdoc.CurrentSchemaContext())
}

func currentStorableVersionTree(tx pgx.Tx, artifactID string, tree *pmdoc.Node) (*pmdoc.Node, error) {
	return storableVersionTree(withSchemaContext(context.Background(), pmdoc.CurrentSchemaContext()), tx, artifactID, tree)
}

func indexVersionWithoutTree(ctx context.Context, tx pgx.Tx, service *Service, artifactID string, version int, versionAt time.Time, markdown string, _ []model.ArtifactBlock, offsets []pmdoc.BlockOffset) error {
	_, _, err := service.indexRenderedVersion(ctx, tx, artifactID, version, versionAt, markdown, offsets, nil, nil, nil)
	return err
}
