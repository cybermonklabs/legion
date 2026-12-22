package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ItemBlocks is the answer of GET /api/v1/comments/{id}/blocks and GET
// /api/v1/messages/{id}/blocks, and what GET /api/v2/comments/{id} and GET /api/v2/messages/{id}
// carry with include=blocks: the comment or message as a graph node, the comment's revision (a
// message records none, its author's edit of it included, so it has none), whether its blocks
// are indexed from the body it stores, and its current blocks in body order. While the item is
// owed an index, or its index was made from another body than the stored one, Indexed is false
// and Blocks is empty: a read writes nothing, and the dashboard's editor then edits the comment
// without carrying block ids.
type ItemBlocks struct {
	Item     model.GraphNode `json:"item"`
	Revision *int            `json:"revision,omitempty"`
	Indexed  bool            `json:"indexed"`
	Blocks   []ItemBlock     `json:"blocks"`
}

// ItemBlock is one current block of a comment or message: its id, its Proof type, its whole text as
// its author wrote it, its reference (none for a block of a direct message, which has no address),
// and From and To, where it starts and ends in the stored body in UTF-16 code units (a JavaScript
// string index). A comment block also carries the revision its text last changed in and that
// revision's time; a message block carries neither, since a message records no revisions and this
// answer reads no changed time for one: the edit that last rewrote a message's block reaches a
// reader as that block's graph node, whose ChangedAt it is. Embedding is where meaning search
// stands on the block (model.BlockEmbedded, model.BlockEmbeddingPending, model.BlockNotEmbedded).
//
// TextTree is the ProseMirror tree Text is shown as, present only for a caller that sent
// `Dispatch-Trees: 1`. It stands on this block because no event payload carries an item's blocks.
type ItemBlock struct {
	ID              string      `json:"id"`
	Type            string      `json:"type"`
	Text            string      `json:"text"`
	TextTree        DisplayTree `json:"text_tree,omitempty"`
	Ref             string      `json:"ref,omitempty"`
	From            int         `json:"from"`
	To              int         `json:"to"`
	ChangedRevision *int        `json:"changed_revision,omitempty"`
	ChangedAt       *time.Time  `json:"changed_at,omitempty"`
	Embedding       string      `json:"embedding"`
}
