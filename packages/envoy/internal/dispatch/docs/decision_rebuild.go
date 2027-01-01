package docs

import (
	"context"
	"fmt"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

// kept for one release: decisions-step
func (r *issueRestore) applyDecisionsStep(ctx context.Context, artifactID string, mutate func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error) error {
	return r.service.applyLiveOperation(ctx, artifactID, DecisionStepActor, liveWriteOptions{decisionsStep: true}, withoutPrevious(mutate))
}

// kept for one release: decisions-step
func (op *liveOperation) rebuildRefused(cause string) error {
	// kept for one release: decisions-step
	if op.decisionsStep {
		return fmt.Errorf("%w: this decisions step write would leave the document's live state past the %d items ygo decodes in one update, because that state keeps every item the document's earlier versions deleted. The decisions step removes those items only while no Dispatch process may hold a room of the document, and the document %s. The decisions step will try again on its next tick",
			ErrDocumentTooLarge, maxUpdateItems, cause)
	}
	return capRebuildRefused(op.capRebuild, cause)
}
