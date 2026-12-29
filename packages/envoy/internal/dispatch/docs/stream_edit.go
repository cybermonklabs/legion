package docs

import (
	"context"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func checkStreamedEditPrecondition(txn *crdt.Transaction, fragment *crdt.YXmlFragment, precondition model.EditPrecondition) (string, error) {
	if err := validateEditPrecondition(precondition); err != nil {
		return "", err
	}
	document, err := pmdoc.StreamDocumentToken(txn, fragment, nil, nil)
	if err != nil {
		return "", err
	}
	var blocks map[string]string
	if precondition.Document == "" && len(precondition.Blocks) > 0 {
		blocks = make(map[string]string, len(precondition.Blocks))
		for _, expected := range precondition.Blocks {
			token, found, err := pmdoc.StreamBlockToken(txn, fragment, expected.ID)
			if err != nil {
				return "", err
			}
			if found {
				blocks[expected.ID] = token
			}
		}
	}
	return compareEditPrecondition(document, blocks, precondition)
}

func (b *sparseBatch) checkPrecondition(document string, precondition model.EditPrecondition) (string, error) {
	if err := validateEditPrecondition(precondition); err != nil {
		return "", err
	}
	var blocks map[string]string
	if precondition.Document == "" && len(precondition.Blocks) > 0 {
		blocks = make(map[string]string, len(precondition.Blocks))
		for _, expected := range precondition.Blocks {
			token, found, err := pmdoc.StreamBlockToken(b.txn, b.fragment, expected.ID)
			if err != nil {
				return "", documentSchemaError(err)
			}
			b.write.blockWork().streamedPass("block token")
			if found {
				blocks[expected.ID] = token
			}
		}
	}
	return compareEditPrecondition(document, blocks, precondition)
}


func checkReviewedTransaction(ctx context.Context, txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
	expected := reviewedDocument(ctx)
	if expected == "" {
		return nil
	}
	current, err := pmdoc.StreamDocumentToken(txn, fragment, nil, nil)
	if err != nil {
		return err
	}
	if current != expected {
		return reviewedDocumentChanged(expected, current)
	}
	return nil
}
