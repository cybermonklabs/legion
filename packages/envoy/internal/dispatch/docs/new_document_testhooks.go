//go:build testhooks

package docs

import (
	"context"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

// CreatedText is what CreateDocument wrote. Node is what QueueNewArtifact wrote of the new document's
// node, which the caller appends under the same event as Blocks (graphstore.QueueCaused).
type CreatedText struct {
	WrittenText
	Node graphstore.Uncaused
}

// CreateDocument creates a markdown document with no request behind it: it queues row's insert
// (whose Kind it sets to doc) and writes markdown as the document's first version, as an upload
// of a new document does (QueueNewArtifact, then WriteDocumentText). ctx is the context Join
// returned, and the caller queues the document's `artifact.created` event
// (ArtifactCreatedEventPayload) after them, appends under it what the document's node write and
// its block index stated (CreatedText.Node and Blocks, graphstore.QueueCaused), commits through
// the ledger and then schedules the document's settlement where the commit left the document
// owing one.
//
// The document owes a settlement only where its tree needs one (seedOwesSettlement). Its first
// version is the one written here, at the head the seed leaves, so a settlement of a tree it has
// nothing to write into would store nothing but the delete of the pending-settlement row the seed
// left, and would load the document's room to do it, a room that then stays resident until the
// idle sweep removes it. CreateDocument takes back what the seed of such a tree owes, in the same
// transaction, so neither resumption, a room load nor Shutdown finds a settlement owed.
func CreateDocument(ctx context.Context, documents API, row NewArtifact, markdown string) (model.Artifact, CreatedText, error) {
	ledger := ledgerFrom(ctx)
	tx, joined := txFromContext(ctx)
	if !joined {
		return model.Artifact{}, CreatedText{}, errUnjoined
	}
	row.Kind = "doc"
	artifact, node, err := QueueNewArtifact(ctx, ledger, row)
	if err != nil {
		return model.Artifact{}, CreatedText{}, err
	}
	written, err := WriteDocumentText(ctx, documents, artifact.ID, markdown, row.CreatedBy, nil, true, nil)
	if err != nil {
		return model.Artifact{}, CreatedText{}, err
	}
	if !seedOwesSettlement(ledger.writtenRendering(artifact.ID).tree) {
		if err := clearSettlementPendingRow(ctx, tx, artifact.ID); err != nil {
			return model.Artifact{}, CreatedText{}, err
		}
		delete(ledger.owedRows, artifact.ID)
		delete(ledger.seeds, artifact.ID)
	}
	artifact.Versions = []model.Version{written.Version}
	return artifact, CreatedText{WrittenText: written, Node: node}, nil
}

func seedOwesSettlement(tree *pmdoc.Node) bool {
	return pmdoc.BlockIDRepairCount(tree) > 0 || pmdoc.HoldsAskBlock(tree) ||
		slices.ContainsFunc(checkBlockNodes(tree), func(node *pmdoc.Node) bool {
			return CarriesCICheck(CheckAttributesOf(node))
		})
}
