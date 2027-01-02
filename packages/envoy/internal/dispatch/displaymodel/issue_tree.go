package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// IssueTreeRead is one page of GET /api/v2/issues/{key}/tree: the nodes of one issue's tree as
// one reader may see them, in the tree's own order, and the relations the store holds between
// them.
//
// Issue is the issue read. Converted is false for a legacy issue whose documents remain artifacts.
// Documents holds its role-document ids (IssueTreeDocuments). The issue's own node carries both again.
//
// Nodes is the page's nodes: first the nodes of the tree, each before its children, in the walk's
// order, then the context nodes the page's nodes name - a parent the read holds no tree node of,
// or the far end of a tuple, including a context node's own tuple - each on the first page that
// names it. Under the issue its memo stands first, the callout its spec opens with; then its
// asks and comments by when each was made, two at one time by their place in their
// documents and then by kind and id; then its typed blocks, by the band of their document - the
// spec, the Verification document, the plan, then every other document as the issue lists them -
// and their position in it. A node whose parent the read holds no tree node of stands under the
// issue, after its own place there, and still names that parent (Parent).
//
// DocumentNodes is each document of kind doc of the issue that is none of its role documents, as
// GET /api/v1/issues/{key}/artifacts lists it (IssueTreeDocumentNode), on the first page of the
// first comment page alone and [] on every other page. Tuples is every relation the store holds
// now between two nodes of the read, of every kind, each end named by the node's store kind and
// id, on the page that holds its near end.
//
// Cursor is where the next page of the same comment page starts, null on its last page, and
// Remaining, beside a cursor alone, counts all the walk's nodes after the page, including every
// node a later read refuses, and each context a later page delivers. Contexts lost with refused
// nodes count for none. It is never 0. CommentsBefore is the position (`<made_at>,<id>`) of the
// oldest comment of the comment page where older comments remain, null where none does: the read
// with `comments_before=<made_at>,<id>` answers the next comment page, the comments older than it and
// no other node of the tree.
//
// View is conversation on a read of the exchange that writes the issue's spec (view=conversation):
// Nodes is then a flat list in pre-order, at most 200 nodes a page, of the tree one reaches from
// the issue. Its roots are each ask, comment and constraint that stands under the issue by a
// current part_of, and each ask or root comment with no part_of of its own that a requirement or
// check stands under. Below a node stand its replies (reply_to, answers, ask_id) and the asks,
// comments, requirements and checks whose current part_of names it.
// The roots, and the children of each node, stand in one order: by rank where the writer gave a
// place, else by when each was made. A thread no such place reaches is not in the read. MayWrite
// is whether the issue is open and the reader's credential would be admitted by a write of the
// issue's project; MaySettle is MayWrite and the credential holds approve. Both are absent on
// every other read.
//
// IndexOwed names the documents of the page whose newest text the block index does not hold yet: the
// blocks of each, their order and their counts are of an earlier version. It is absent where none is,
// and on a read of the exchange.
//
// Lenses is on the first page of a read of the exchange and on the first page of the tree read with
// no branch, cursor or comments_before: each lens on the issue itself, with the lenses under it, as a
// node's Lenses lists them (IssueTreeNode), as many as fit in a quarter of the page's bytes, at least
// one. Where more remain, Cursor is set though no node may remain, and each page it leads to holds
// the next of them in Lenses, in the same order, until Cursor leads to none. It is absent where none
// is.
type IssueTreeRead struct {
	Issue          string                  `json:"issue"`
	View           string                  `json:"view,omitempty" enum:"plan,conversation"`
	Converted      bool                    `json:"converted"`
	Documents      *IssueTreeDocuments     `json:"documents"`
	Nodes          []IssueTreeNode         `json:"nodes" nullable:"false"`
	DocumentNodes  []IssueTreeDocumentNode `json:"document_nodes" nullable:"false"`
	Tuples         []IssueTreeTuple        `json:"tuples" nullable:"false"`
	Cursor         *string                 `json:"cursor"`
	Remaining      *int                    `json:"remaining"`
	CommentsBefore *string                 `json:"comments_before"`
	MayWrite       *bool                   `json:"may_write,omitempty"`
	MaySettle      *bool                   `json:"may_settle,omitempty"`
	IndexOwed      *IndexOwed              `json:"index_owed,omitempty"`
	Lenses         []LensRead              `json:"lenses,omitempty"`
}

// IssueTreeDocuments is an issue's role documents by artifact id, each null where the issue holds
// none: the spec, the Verification document and the plan, as the role predicates find them (a file
// whose name gives a role's slug is none of them).
type IssueTreeDocuments struct {
	Spec         *string `json:"spec"`
	Verification *string `json:"verification"`
	Plan         *string `json:"plan"`
}

// IssueTreeDocumentNode is a document of kind doc of an issue that the tree does not open: its
// artifact id, its slug, and BlockCount, the number of blocks GET /api/v1/artifacts/{id}/blocks
// lists for it, where a page reads them when its reader opens it.
type IssueTreeDocumentNode struct {
	ArtifactID string `json:"artifact_id"`
	Slug       string `json:"slug"`
	BlockCount int    `json:"block_count"`
}

// IssueTreeNode is one node of a tree read.
//
// Kind and ID are the node's store kind and id: an issue's key, an ask's or a comment's
// uuid, a document's ref_key, and a block's address in its document, `<ref_key>#<block
// id>` (refs.BlockAddress); BlockID is a block's id within its document alone, which another
// document's block may share. Supertag is a typed block's type, and every other node's kind. Role
// is `tree` for a node of the tree, `query` for a Plan task or role, and `context` for a node the
// page answers because a node of the page names it, as its parent or at a tuple's far end.
//
// Parent is the node it stands under, its store kind and id, its supertag and the first line of
// its words, null on the issue's own node and on a context node. A comment stands under the comment it answers
// (answers), else its reply_to, else its ask, else the node the existing comment loader gives it. A
// node whose parent the reader may not see, or that no source holds any longer, stands under the
// nearest node above it the reader may see, and names that node; nothing of the hidden one is
// answered. RepliesToBlock is the block of its parent a reply names (replies_to_block), the `Re:`
// block, by its store kind and id: a pointer, never the reply's parent, absent where the reply
// names none or its parent is hidden.
//
// Author is the node's authors as its source records them, [] for none. State and Visibility are
// its node state and visibility. MadeAt is when it was made, null where no source records a time.
// PlacementSeq is the seq of the current part_of tuple the block index stated for a document's
// block, the placement revision a move of the block will name; no source of an issue whose
// documents are still their artifacts holds one for any other node, nor for a block of a document
// that still owes its block index, and there the member is absent, never null or 0. EditedAt,
// DeletedAt and DeletedBy are a comment's marks, absent where it holds none.
// Rank is the current stored rank value, null where no legacy source states one; document order
// still comes from the document parser. Attributes retains current stored values except text and
// rank, with parsed block attributes available before the block index catches up. Text is an
// issue's title, an ask's question, conversation prose, or a typed block's Markdown. Context uses
// an edge's words, except for a source whose own read supplies complete text. TextTree is present
// only for `Dispatch-Trees: 1` and uses the source read's display mode and footnote definitions.
// AttributeTrees is present under the same header for known non-empty prose attributes alone:
// constraints' standard, reference, measurement, value and taken_where; risks' heading,
// early_warning and prevention; lenses' verdict; and lens_kind and interaction words. These
// attributes use the latest display mode their own source reads use.
//
// Document is where a typed block stands. The branch reads the node's own text;
// the ask and decisions reads supply the option and decision details.
// Converted and Documents are the issue's, on the issue's own node alone.
//
// The conversation view adds, only where they apply: Answer on an answered ask; Revision on a
// requirement or a check, the revision a write of the node names (graphstore.NodeRevision);
// WordsRevision on a comment that is not deleted and on an open ask but an approval request, the
// revision of its words that an edit of them names (refs.WordsRevisionSQL), which is no revision
// that a move of it names;
// Serves on a check, the address of each requirement it serves; InformedBy on a requirement, the
// canonical address of each ask, comment (`dispatch://<ISSUE>/<kind>/<id>`) or constraint
// (`dispatch://constraint/<id>`) its writer named as informing it beside the source it stands
// under, in the order they were named, but one the reader may not see or that is gone or deleted;
// On on a comment written on a
// document's text; and Under on an ask or a comment that a current part_of places, the canonical
// dispatch:// address of the node it names (`dispatch://<ISSUE>`, `dispatch://<ISSUE>/ask/<id>`,
// `dispatch://<ISSUE>/comment/<id>`,
// `dispatch://requirement/<id>` or `dispatch://check/<id>`), absent on a reply and where the reader
// may not see that node; and RespondsTo on an ask or a comment whose writer said it responds to an
// earlier ask or comment of the issue that stood under the same node (graphstore.TupleRespondsTo),
// that row's canonical address (`dispatch://<ISSUE>/ask/<id>` or `dispatch://<ISSUE>/comment/<id>`),
// absent where it holds no link and where the reader may not see that row. FailedDeliveries is on
// a comment that is not deleted: for each target its delivery attempts name, the newest attempt
// where that attempt failed, as the comment's own read gives it. A target that answered the comment
// is left out, since it has the comment. FailedDeliveries is absent where no target is left. A
// requirement or a check that is gone has State rejected, with RejectedBy and RejectedAt from the write that made it
// gone, and keeps its place and what stands under it;
// one that its writer made gone itself, a withdrawal, has State withdrawn, with WithdrawnBy and
// WithdrawnAt, while a listed node stands under it, and is not in the read with nothing under it.
// Its writer is the same session or personal token that wrote it, or the same person acting
// through neither (graphstore.SameWriterSQL). An ask that was retracted reads the same way, with
// its question and with WithdrawnBy and WithdrawnAt from its resolution. A comment
// that was deleted has State deleted, no text, DeletedBy and DeletedAt while a listed node stands
// under it, and is not in the read with nothing under it. A requirement's or a check's Attributes
// are its current values but its text, its rank and its node's state, visibility, project and
// parties: a check's are its check fields.
//
// A supersession (graphstore.KindSupersession) is no node of the read. Supersession is the mark on the
// head of its branch: an ask or a comment, or, with of answer, an ask whose current answer is
// the head and that has no mark of its own. Superseded is on each row of a branch, the head included:
// the head's children and theirs, and each ask and comment that responds to a row of the branch, with
// what stands under it. An answer's branch is the rows under its ask from the time it was first given to
// the time another answer replaced it. A row in several branches names the nearest mark that holds, else
// the nearest that waits. The row's own members say what they say without a mark: a requirement with
// Superseded settled is not in the spec, and one with Superseded proposed waits for the person.
// SupersededAnswers is each answer of an ask that has a mark, oldest first, the current one included.
//
// Lenses and Readings are in the tree read and in the conversation view, each absent where it holds
// none. Lenses is each lens whose part_of names the node and that the reader may see, and, in the
// same list, each lens on one of those lenses or on one of their findings or risks, and so on,
// however deep, each as GET /api/v2/lenses lists it (LensRead), in the order they were invoked. A
// lens that stands on a node the reader may not see is in no list and in no lens's triggered_by or
// triggered. Readings is on an ask, in the conversation view an answered one, and in the tree read
// on a decision block too: each reading the reader may see whose part_of names the node, at any
// state but gone, in the order they were made (IssueTreeReading).
type IssueTreeNode struct {
	ChildCount       int                     `json:"child_count"`
	ChildrenCursor   *string                 `json:"children_cursor,omitempty"`
	Child            *model.IssueChild       `json:"child,omitempty"`
	Kind             string                  `json:"kind"`
	ID               string                  `json:"id"`
	BlockID          string                  `json:"block_id,omitempty"`
	Supertag         string                  `json:"supertag"`
	Role             string                  `json:"role" enum:"tree,context,query"`
	Parent           *IssueTreeParent        `json:"parent"`
	RepliesToBlock   *IssueTreeEnd           `json:"replies_to_block,omitempty"`
	Rank             *string                 `json:"rank"`
	Author           []model.Actor           `json:"author" nullable:"false"`
	State            string                  `json:"state" enum:"live,gone,proposed,settled,overtaken,rejected,withdrawn,deleted"`
	Visibility       string                  `json:"visibility" enum:"project,author"`
	MadeAt           *time.Time              `json:"made_at"`
	PlacementSeq     *int64                  `json:"placement_seq,omitempty"`
	EditedAt         *time.Time              `json:"edited_at,omitempty"`
	DeletedAt        *time.Time              `json:"deleted_at,omitempty"`
	DeletedBy        *model.Actor            `json:"deleted_by,omitempty"`
	RejectedAt       *time.Time              `json:"rejected_at,omitempty"`
	RejectedBy       *model.Actor            `json:"rejected_by,omitempty"`
	WithdrawnAt      *time.Time              `json:"withdrawn_at,omitempty"`
	WithdrawnBy      *model.Actor            `json:"withdrawn_by,omitempty"`
	Attributes       map[string]string       `json:"attributes" nullable:"false"`
	AttributeTrees   map[string]DisplayTree  `json:"attribute_trees,omitempty"`
	Text             string                  `json:"text"`
	TextTree         DisplayTree             `json:"text_tree,omitempty"`
	Document         *IssueTreeDocument      `json:"document,omitempty"`
	Issue            string                  `json:"issue,omitempty"`
	PlanPosition     *int                    `json:"plan_position,omitempty"`
	PlanStart        *int                    `json:"plan_start,omitempty"`
	PlanDone         *int                    `json:"plan_done,omitempty"`
	PlanCycle        []string                `json:"plan_cycle,omitempty"`
	Converted        *bool                   `json:"converted,omitempty"`
	Documents        *IssueTreeDocuments     `json:"documents,omitempty"`
	Answer           *IssueTreeAnswer        `json:"answer,omitempty"`
	Resolution       *IssueTreeResolution    `json:"resolution,omitempty"`
	Revision         string                  `json:"revision,omitempty"`
	WordsRevision    string                  `json:"words_revision,omitempty"`
	Serves           []string                `json:"serves,omitempty"`
	InformedBy       []string                `json:"informed_by,omitempty"`
	On               *IssueTreeOn            `json:"on,omitempty"`
	Under            string                  `json:"under,omitempty"`
	RespondsTo       string                  `json:"responds_to,omitempty"`
	FailedDeliveries []model.CommentDelivery `json:"failed_deliveries,omitempty"`

	Supersession      *IssueTreeSupersession      `json:"supersession,omitempty"`
	Superseded        *IssueTreeSuperseded        `json:"superseded,omitempty"`
	SupersededAnswers []IssueTreeSupersededAnswer `json:"superseded_answers,omitempty"`

	Lenses   []LensRead         `json:"lenses,omitempty"`
	Readings []IssueTreeReading `json:"readings,omitempty"`
}

// IssueTreeReading is a reading of an answered ask, the words an agent wrote of how it reads the
// answer: the reading's block address, its words, the author its authored_by tuple names (null where
// it names none), when it was made, and its state. Under `Dispatch-Trees: 1`, TextTree is its words'
// display tree.
type IssueTreeReading struct {
	Address   string           `json:"address"`
	Text      string           `json:"text"`
	TextTree  DisplayTree      `json:"text_tree,omitempty"`
	Author    *ReasoningAuthor `json:"author"`
	CreatedAt time.Time        `json:"created_at"`
	State     string           `json:"state" enum:"live,proposed,settled,overtaken"`
}

// IssueTreeSupersession is the mark that supersedes a branch: its id (its address is
// `dispatch://supersession/<id>`), the revision a write of it names, who wrote it and when, and of,
// answer where the head is the ask's answer. State is settled where the mark holds: a person agreed to
// it, or its branch holds no requirement that is not gone. It is proposed where the branch holds one and
// no person agreed, so a requirement that comes under a mark no person agreed to makes it wait again.
type IssueTreeSupersession struct {
	ID       string      `json:"id"`
	Revision string      `json:"revision"`
	State    string      `json:"state" enum:"proposed,settled"`
	By       model.Actor `json:"by"`
	At       time.Time   `json:"at"`
	Of       string      `json:"of,omitempty" enum:"answer"`
}

// IssueTreeSuperseded names, on a row of a superseded branch, the id of the branch's mark and its
// state (IssueTreeSupersession).
type IssueTreeSuperseded struct {
	By    string `json:"by"`
	State string `json:"state" enum:"proposed,settled"`
}

// IssueTreeSupersededAnswer is an answer of an ask that has a mark: its words as they last stood (At),
// when it was first given (FirstAt), and when the next answer took its place (ReplacedAt), absent while
// none has. A correction with no mark between the two texts is the same answer.
type IssueTreeSupersededAnswer struct {
	IssueTreeAnswer
	ReplacedAt   *time.Time            `json:"replaced_at,omitempty"`
	Supersession IssueTreeSupersession `json:"supersession"`
}

// IssueTreeOn is the place in a document's text a comment was written on: the document's address
// (refs.ArtifactRef) and slug, and the words it quotes, at most 200 characters. Document and Slug
// are absent where the reader may not see the document or it is retired or deleted; Quote is absent
// where the reader may not see the document.
type IssueTreeOn struct {
	Document string `json:"document,omitempty"`
	Slug     string `json:"slug,omitempty"`
	Quote    string `json:"quote,omitempty"`
}

// IssueTreeAnswer is the current answer of an ask: the person who gave it, with the agent that
// gave it for them in By's act, when (At, the time of its latest change), the labels of the options
// it chose, [] for none, and its words, null for none. FirstAt is the time of the first answer the
// ask holds since it last held none: equal to At where the answer never changed, and the time of
// the new first answer where the ask opened again and was answered anew. Under
// `Dispatch-Trees: 1`, SelectedTrees holds each label's display tree, in the order of Selected, and
// TextTree is the words' display tree.
type IssueTreeAnswer struct {
	By            model.Actor   `json:"by"`
	At            time.Time     `json:"at"`
	FirstAt       time.Time     `json:"first_at"`
	Selected      []string      `json:"selected" nullable:"false"`
	SelectedTrees []DisplayTree `json:"selected_trees,omitempty"`
	Text          *string       `json:"text"`
	TextTree      DisplayTree   `json:"text_tree,omitempty"`
}

// IssueTreeResolution is the close of an ask that no answer ended: the kind of close its writer
// chose (resolved, retracted or declined), the reason they gave, who wrote it and when. An ask
// carries it in place of an answer, and an ask that is neither answered nor closed carries
// neither. Under `Dispatch-Trees: 1`, ReasonTree holds the reason's display tree.
type IssueTreeResolution struct {
	Kind       string      `json:"kind"`
	Reason     string      `json:"reason"`
	ReasonTree DisplayTree `json:"reason_tree,omitempty"`
	By         model.Actor `json:"by"`
	At         time.Time   `json:"at"`
}

// IssueTreeParent is the node a node of a tree read stands under, named so a page can draw it in
// one line without a second read.
type IssueTreeParent struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	Supertag  string `json:"supertag"`
	FirstLine string `json:"first_line"`
}

// IssueTreeEnd names a node by its store kind and id: an end of a tuple.
type IssueTreeEnd struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// IssueTreeTuple is one relation between two nodes of a tree read: its kind and its two ends.
type IssueTreeTuple struct {
	Kind string       `json:"kind"`
	From IssueTreeEnd `json:"from"`
	To   IssueTreeEnd `json:"to"`
}

// IssueTreeDocument is where a node of a document stands: the document's artifact id and slug,
// and a position that rises from each block of the document to the next. It has gaps and is no index.
type IssueTreeDocument struct {
	ArtifactID string `json:"artifact_id"`
	Slug       string `json:"slug"`
	Position   int    `json:"position"`
	Version    int    `json:"version,omitempty"`
	// TextVersion is the version of the document that the node's text is of.
	TextVersion int `json:"-"`
}
