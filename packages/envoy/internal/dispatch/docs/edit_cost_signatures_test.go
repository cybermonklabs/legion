package docs

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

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
	_, _, err := service.indexRenderedVersion(withSchemaContext(ctx, operationSchema(ctx)), tx, artifactID, version, versionAt, markdown, offsets, nil, nil, nil)
	return err
}

func currentTreeOfUnshared(doc *crdt.Doc) (pmdoc.ValidDocument, error) {
	return treeOfUnshared(doc, pmdoc.CurrentSchemaContext())
}

func currentWeighRendering(before, after string) error {
	return weighRendering(pmdoc.CurrentSchemaContext(), before, after)
}

func currentDocumentBlocks(tree *pmdoc.Node) (string, []model.ArtifactBlock, error) {
	return documentBlocks(pmdoc.CurrentSchemaContext(), tree)
}

func currentDocTreeOf(ctx context.Context, service *Service, artifactID string) (*pmdoc.Node, error) {
	return service.docTree(ctx, artifactID, pmdoc.CurrentSchemaContext())
}

func currentStoredTreeOf(ctx context.Context, service *Service, artifactID string) (*pmdoc.Node, error) {
	return service.storedTree(ctx, artifactID, pmdoc.CurrentSchemaContext())
}

func currentTokenOf(ctx context.Context, service *Service, artifactID string) (string, error) {
	return service.currentToken(ctx, artifactID, pmdoc.CurrentSchemaContext())
}
