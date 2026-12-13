package pmdoc

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// RenderBuiltTree is Render of a tree a client built rather than one read from markdown, held to
// what one document may hold. A tree whose markdown would nest more than maxNesting blocks inside
// one another, which no reader reads back as written, is refused as ErrSchema before anything is
// written. Markdown past MaxDocumentBytes is refused as ErrRenderTooLarge, and the serializer's
// writing stops at builtTreeCeiling, having assembled no more than that: each line of a
// container's content repeats the container's prefix, and a table pads every row to its widest
// cells, so a small tree can write far more markdown than it holds.
func RenderBuiltTree(doc *Node) (string, error) {
	if doc != nil {
		if err := doc.Validate(); err != nil {
			return "", err
		}
		if nesting := blockNesting(doc, false); nesting > maxNesting {
			return "", fmt.Errorf("%w: the tree nests %d blocks inside one another; %s", ErrSchema, nesting, blockBound)
		}
	}
	r, err := renderViaEngine(doc, maxSpanCells, engineWriting{ceiling: builtTreeCeiling, cap: MaxDocumentBytes})
	if err != nil {
		return "", err
	}
	if written := len(r.Markdown); written > MaxDocumentBytes {
		return "", fmt.Errorf("%w: the tree writes %d bytes of markdown, and a document holds at most %d", ErrRenderTooLarge, written, MaxDocumentBytes)
	}
	return r.Markdown, nil
}

// builtTreeCeiling is where RenderBuiltTree's writing stops, in the UTF-16 units the serializer
// counts, set where no writing whose markdown fits MaxDocumentBytes reaches, so the stop never
// refuses a tree the length check would take. The serializer counts the parts its containers
// assemble (packages/proof-editor/src/engine-host.ts, WritingBound), which are at most the writing
// its root handler answers. That writing is the markdown but for one step after it
// (packages/proof-editor/src/whole-character-references.ts): a character outside the Basic
// Multilingual Plane beside a strong, emphasis or strikethrough run is written as one half of its
// surrogate pair and a reference of the other half, nine units, then joined into one reference of
// nine or ten bytes, or, where that reference reads as U+FFFD, into the character itself, four
// bytes. Every other unit of the writing is a unit of the markdown, which is at least one byte, so
// the writing holds at most 9/4 units for each byte of the markdown.
//
// Beside U+0085 the serializer writes a document again in other spellings of the textblocks there
// (packages/proof-editor/src/without-empty-texts.ts). The ceiling applies to every writing, and is
// a fixed multiple of MaxDocumentBytes, never a multiple of another writing's size: any writing
// that fits the document cap reaches the read-back that chooses between it and the first writing.
// A second writing past the cap cannot be kept, and the first writing is kept instead where it
// fits, with the permitted loss of a mark beside U+000B or U+0085 unchanged. The cap, not a choice's
// failure to read back, is the only refusal: the kept writing passes MaxDocumentBytes, or no writing
// the unchanged choice could keep fits.
const builtTreeCeiling = MaxDocumentBytes * 9 / 4

// ErrRenderTooLarge is a built tree (RenderBuiltTree) whose markdown passes MaxDocumentBytes: the
// tree is well formed, and writes more markdown than one document may hold. It is not ErrSchema.
var ErrRenderTooLarge = errors.New("rendered markdown too large")

// engineWriteWithin is engineWrite held to limits (mdengine.Engine.WriteWithin): where no writing
// the serializer may keep within them remains, the write is refused as ErrRenderTooLarge with the
// engine's refusal.
func engineWriteWithin(doc *Node, limits mdengine.WriteLimits) (mdengine.WriteResult, error) {
	e, err := engine()
	if err != nil {
		return mdengine.WriteResult{}, err
	}
	raw, err := engineWriteJSON(doc)
	if err != nil {
		return mdengine.WriteResult{}, err
	}
	result, err := e.WriteWithin(context.Background(), raw, limits)
	var refusal *mdengine.Refusal
	if errors.As(err, &refusal) && refusal.Kind == mdengine.RefusalPastCeiling {
		return mdengine.WriteResult{}, fmt.Errorf("%w: %w", ErrRenderTooLarge, refusal)
	}
	if err != nil {
		return mdengine.WriteResult{}, err
	}
	renderWork.Add(uint64(len(result.Markdown)))
	return result, nil
}
