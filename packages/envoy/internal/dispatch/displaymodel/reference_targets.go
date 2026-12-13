package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ReferenceTarget is what one reference of a batched reference read points at: Ref, the
// reference as the request named it, Kind, the kind of node it names (a model.GraphNode kind), Name,
// the words a reader is shown for the target in place of its text (refs.TargetNames), and Gone,
// whether nothing answers to that reference now. A gone target carries no name: its node was
// deleted, so there is nothing left to name it by. A file or an image a delete took is gone too,
// since no byte of it is served, and so is a version of a live one that the reference pins and a
// delete took; such a member keeps the file's name, which the delete keeps, beside the delete's
// mark (DeletedAt, DeletedBy). Status is the issue's status as its issues.status column stores it
// ("in_progress", "done"), read beside its name (refs.TargetNames): only a member whose Kind is
// issue and which is not gone carries one, and the key is left out of every other member.
// Ambiguous says why a member is gone when its reference writes a short id that two or more items
// carry: the read answers that member gone and answers every other member, where GET
// /api/v1/references refuses such an id with a 409.
// TextTree is a block's whole text as the tree a reader is shown, every link and dispatch://
// reference kept and nothing cut, where Name stops at the block's stored excerpt: a typed
// block's is of its own content, what stands between its opening line and its closing one, read
// by the block's kind. A document's block has the closing fence's indentation taken out of each
// line, which a block in a list item or a footnote definition carries; a block of a comment, a
// message or an ask, stored from the start of its line, has its opening line's indentation, up
// to three spaces, taken off before the directive is read and up to as many columns taken off
// each later line, as its own text's parse reads them, the indentation left on a line, and the
// spaces or tabs after a list marker or `>`, written as spaces with each tab counted to the next
// multiple of four from its own column. With its opening line at column 0, such a block keeps
// every line as written; an opening line four spaces or a tab in opens no typed block, so that
// text answers the tree of its whole stored text. A document's block that stands in a list item,
// a quote or a footnote definition, a list or a quote among them, has its containers' prefix taken
// off each line after the first, outermost first, the containers read from the block index, so a
// typed block in a quote answers the tree of its content, as one at the top level does, and a list
// in a list item the tree of its own items. A document's block whose bytes stand at two or more
// starts that container syntax allows in its outermost container's text, where two of those starts
// write different prefixes, as where a code block before it in the same quote holds the same bytes
// after a quote marker of its own, takes its prefix from its own range in its document's parse, or
// from the first such start where that parse gives it no range or where the request has already
// read the 16 documents it reads at most for such blocks and for footnote definitions. A
// document's block whose placement in its outermost container's text passes the request's budget
// of placement work takes its prefix from its own range in its document's parse too, within those
// 16 documents, and past them, or where that parse gives it no range, reads as a block whose
// containers the block index does not record. Where the block index records no container of a
// document's block, a typed block has the prefix its closing fence carries taken off each line
// after the first, as the coverage and the results reads take it, and any other block answers the
// tree of its stored text as it stands. A block of a comment, a message or an ask whose closing
// fence stands four spaces or a tab in answers the tree of its whole stored text, its opening line
// included, since that fence closes nothing in its text. Only a member whose Kind is block carries
// one, and only for a caller that sent `Dispatch-Trees: 1`.
type ReferenceTarget struct {
	Ref    string `json:"ref"`
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Gone   bool   `json:"gone"`
	Status string `json:"status,omitempty" description:"the issue's status, for a member naming an issue that is not gone"`
	// Ambiguous is true for a reference whose short id two or more items carry in the scope
	// that the reference names. Such a member is gone, with the name "", and every other
	// member of the read is answered. The key is left out otherwise.
	Ambiguous bool `json:"ambiguous,omitempty"`
	// EditedAt is the time the author of a comment or a message last edited it, on a member
	// naming the post or a block of it, as the post's graph node carries it; absent on a post
	// never edited and on a member of any other kind.
	EditedAt *time.Time `json:"edited_at,omitempty"`
	// DeletedAt and DeletedBy mark a comment or a message its author deleted, as every read of
	// the post carries them (model.Comment, model.Message). A member naming the post is not gone, since the
	// post keeps its place, and its name is "", the body the delete cleared; a member naming a
	// block of it is gone, with no name and no tree, since the delete removed every block, and
	// the mark says why. They mark a member naming a document its delete marked too, which is not
	// gone and keeps its name; a member naming a block of such a document is not gone either and
	// carries the same mark, with no name or tree. They mark a member naming a file or an image
	// whose delete took its newest version, with that version's mark, and one pinning a version of
	// a live file or image that a delete took (`@v<N>`, or a dashboard page's ?v= or ?version=),
	// with that version's mark; either is gone and keeps the file's name. Both are absent on a post
	// that stands, on a live document, on a live file and a live version a member pins, and on
	// every other kind.
	DeletedAt *time.Time   `json:"deleted_at,omitempty"`
	DeletedBy *model.Actor `json:"deleted_by,omitempty"`
	// Author is the actor that made the target, on a member naming a comment, a message or an
	// ask, a block of a comment or a message, or a part of an ask, as the target's graph node
	// carries its first maker (model.GraphNode.MadeBy): a comment's or a message's author, and so a
	// block of one's, an ask's asker, and for a part of an ask the one that made that part, the
	// asker for the question and an option and the answerer for the answer. A deleted post's
	// member carries it, since the post keeps its place. Absent on a member of any other kind,
	// on a gone member, a block of a deleted post among them, and where no maker is recorded.
	Author *model.Actor `json:"author,omitempty"`
	// AskPart is the type of a part of an ask, on a member naming that part: question, option
	// or answer (refs.AskParts). Absent on a gone member and on every other kind, a block of a
	// comment or a message included.
	AskPart string `json:"ask_part,omitempty" enum:"question,option,answer"`
	// DocumentName is the name of the project document an ask or a comment is written on, as
	// every read of that document names it (model.Artifact.Name), on a member naming the ask or the
	// comment, a part of the ask or a block of the comment: the owner such a reference names
	// in place of an issue. Absent on a member naming an item of an issue, an item of that
	// issue's documents included, on a gone member and on every other kind.
	DocumentName string      `json:"document_name,omitempty"`
	TextTree     DisplayTree `json:"text_tree,omitempty"`
	// NameTree is Name as the tree a reader is shown, on a member naming an interaction, a lens,
	// a risk, a constraint or a lens kind that is not gone, whose name is the head of its stored
	// text, and only for a caller that sent `Dispatch-Trees: 1`. A member of any other kind
	// carries none: a block's whole text is its TextTree.
	NameTree DisplayTree `json:"name_tree,omitempty"`
}

// ReferenceTargets is GET /api/v1/reference-targets: one member per ?ref= the request named, in
// the request's order, a reference named twice answered twice.
type ReferenceTargets struct {
	Targets []ReferenceTarget `json:"targets"`
}
