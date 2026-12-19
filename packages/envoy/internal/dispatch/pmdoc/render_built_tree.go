package pmdoc

import (
	"errors"
	"fmt"
)

// RenderBuiltTree is Render of a client-built tree, held to the reader's block and typed-block
// nesting limits and the Markdown byte limit of one document. The render stops once its markdown
// passes that limit, and a run's respelling search, whose writings are not the markdown, is held
// only by the writing it keeps (inlineWithEscapes).
func RenderBuiltTree(doc *Node) (string, error) {
	if doc != nil {
		if err := doc.Validate(); err != nil {
			return "", err
		}
		for _, typed := range []bool{false, true} {
			if err := treeNestingRefusal(doc, typed); err != nil {
				return "", err
			}
		}
	}
	r, err := renderDocument(doc, maxSpanCells, false, false, MaxDocumentBytes)
	if err != nil {
		return "", err
	}
	if r.b.Len() > MaxDocumentBytes {
		return "", pastByteLimit
	}
	return r.b.String(), nil
}

// ErrRenderTooLarge is a built tree whose kept Markdown exceeds the document byte limit.
var ErrRenderTooLarge = errors.New("rendered markdown too large")

// pastByteLimit stops a bounded write by unwinding to recoverPanic, which answers it without
// logging or wrapping it in ErrPanic. Skipping writes would leave the renderer reading offsets of
// bytes it did not write.
var pastByteLimit = fmt.Errorf("%w: a document holds at most %d bytes of markdown", ErrRenderTooLarge, MaxDocumentBytes)
