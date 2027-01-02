package docs

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// CopySeedUpdate encodes storedMarkdown, the newest version of a document as a load test's copy rewrote it, as the one
// update that fills the document's emptied room. It reads the text as RebuildDocument reads a saved version, so what the
// server alone writes, such as the recorded answer of an ask, stays.
func CopySeedUpdate(storedMarkdown string) ([]byte, error) {
	parsed, err := pmdoc.ParseRendering(storedMarkdown)
	if err != nil {
		return nil, documentSchemaError(err)
	}
	if err := validateStoredAskBlocks(parsed); err != nil {
		return nil, &ErrInvalidAskBlock{Reason: err}
	}
	seed, err := encodeDocumentTreeHolding(parsed, parsed, nil)
	if err != nil {
		return nil, fmt.Errorf("seed copied document tree: %w", err)
	}
	return seed, nil
}
