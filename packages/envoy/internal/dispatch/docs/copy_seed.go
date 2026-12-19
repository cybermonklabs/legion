package docs

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// CopySeedUpdate encodes storedMarkdown, a document's newest saved version as the load-test copy
// remapped or replaced it, into the single durable Yjs update that seeds that document's emptied
// room. It runs the stored-version path of RebuildDocument: pmdoc.ParseRendering reads the
// server's own rendering without spending a caller write budget or stripping server-owned block
// attributes (such as an answered ask's recorded state), validateStoredAskBlocks holds ask blocks
// to the stored-tree rule (accepting an ask with options and an empty question that a stored
// version may hold), and encodeDocumentTreeHolding encodes the tree holding itself so elements
// this build reads but may not create yet stay intact.
//
// Callers delete the document's Yjs rows (doc_updates, doc_snapshots, doc_checkpoints) and append
// the returned update inside one transaction through PgVersioned.AppendUpdateTx, then set the
// newest artifact_versions row's doc_update_version to the room version that append returns, so
// no new document version is written and later edits count against the seed.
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
