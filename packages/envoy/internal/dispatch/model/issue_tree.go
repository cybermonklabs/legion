package model

import "time"

// IssueTreeRead is one page of GET /api/v1/issues/{key}/tree: the nodes of one issue's tree as
// one reader may see them, in the tree's own order, and the relations the store holds between
// them.
//
// Issue is the issue read. Converted is false for a legacy issue whose documents remain artifacts.
// Documents holds its role-document ids (IssueTreeDocuments). The issue's own node carries both again.
// View is present only for spec, verification or decisions selection. Kinds is present only on a
// kind read: the kinds it filters by, sorted and each once, as its cursor binds them, so a reader
// tells a filtered answer from the whole walk a server that reads no kind answers. Without view or
// kind the response is the retained skeleton. Kind filters use the same builder and ordering.
//
// Nodes is the page's nodes: first the nodes of the tree, each before its children, in the walk's
// order, then the context nodes the page's nodes name - a parent the read holds no tree node of,
// or the far end of a tuple, including a context node's own tuple - each on the first page that
// names it. Under the issue its memo stands first, the callout its spec opens with; then its
// asks, comments and messages by when each was made, two at one time by their place in their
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
type IssueTreeRead struct {
	Issue          string                  `json:"issue"`
	Converted      bool                    `json:"converted"`
	Documents      *IssueTreeDocuments     `json:"documents"`
	View           string                  `json:"view,omitempty" enum:"conversation,graph,spec,verification,decisions"`
	Kinds          []string                `json:"kinds,omitempty"`
	Counts         *IssueTreeCounts        `json:"counts,omitempty"`
	Nodes          []IssueTreeNode         `json:"nodes" nullable:"false"`
	DocumentNodes  []IssueTreeDocumentNode `json:"document_nodes" nullable:"false"`
	Tuples         []IssueTreeTuple        `json:"tuples" nullable:"false"`
	Cursor         *string                 `json:"cursor"`
	Remaining      *int                    `json:"remaining"`
	CommentsBefore *string                 `json:"comments_before"`
}

// IssueTreeCounts holds each served filter view's visible main-kind member total for the requested
// issue, counted over the same narrowed walk and visibility passes as the page's nodes. Plan is
// present only once view=plan is served.
type IssueTreeCounts struct {
	Spec         int  `json:"spec"`
	Verification int  `json:"verification"`
	Decisions    int  `json:"decisions"`
	Plan         *int `json:"plan,omitempty"`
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
// Kind and ID are the node's store kind and id: an issue's key, an ask's, a comment's or a
// message's uuid, a document's ref_key, and a block's address in its document, `<ref_key>#<block
// id>` (refs.BlockAddress); BlockID is a block's id within its document alone, which another
// document's block may share. Supertag is a typed block's type, and every other node's kind. Role
// is `tree` for no-view membership, `query` for a view's members and `context` for required context.
// Every own requirement in Verification is a pageable context walk entry, including a zero-check
// requirement. Other context is delivered on its first reference page.
//
// Parent is the node it stands under, its store kind and id, its supertag and the first line of
// its words, null on the issue's own node, detached context and text comments admitted as context.
// Compulsory context walk entries may name parents already held by the selection. A message stands
// under the message it answers (in_reply_to), else the issue; a comment under the comment it answers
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
// DeletedAt and DeletedBy are a comment's or a message's marks, absent where it holds none.
// Rank is the current stored rank value, null where no legacy source states one; document order
// still comes from the document parser. Attributes retains current stored values except text and
// rank, with parsed block attributes available before the block index catches up. Text is an
// issue's title, an ask's question, conversation prose, or a typed block's Markdown. Context uses
// an edge's words, except for a source whose own read supplies complete text. TextTree is present
// only for `Dispatch-Trees: 1` and uses the source read's display mode and footnote definitions.
//
// Document is where a typed block stands, and an ask written in a block. Ask is an ask's wording
// and answer, on a question alone: an approval request carries none, and a declined question no
// answer. Converted and Documents are the issue's, on the issue's own node alone.
// Checks is the existing coverage reader's count, present even at zero on a requirement. Check
// retains the existing result reader's comparison and pass_stands, and each result is one separate
// node with singular Result, the complete CheckResult. Issue and ReadOnly identify foreign evidence.
type IssueTreeNode struct {
	Kind           string              `json:"kind"`
	ID             string              `json:"id"`
	BlockID        string              `json:"block_id,omitempty"`
	Supertag       string              `json:"supertag"`
	Role           string              `json:"role" enum:"tree,query,context"`
	Parent         *IssueTreeParent    `json:"parent"`
	RepliesToBlock *IssueTreeEnd       `json:"replies_to_block,omitempty"`
	Rank           *string             `json:"rank"`
	Author         []Actor             `json:"author" nullable:"false"`
	State          string              `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility     string              `json:"visibility" enum:"project,author"`
	MadeAt         *time.Time          `json:"made_at"`
	PlacementSeq   *int64              `json:"placement_seq,omitempty"`
	EditedAt       *time.Time          `json:"edited_at,omitempty"`
	DeletedAt      *time.Time          `json:"deleted_at,omitempty"`
	DeletedBy      *Actor              `json:"deleted_by,omitempty"`
	Attributes     map[string]string   `json:"attributes" nullable:"false"`
	Text           string              `json:"text"`
	TextTree       DisplayTree         `json:"text_tree,omitempty"`
	Document       *IssueTreeDocument  `json:"document,omitempty"`
	Decision       *IssueTreeDecision  `json:"decision,omitempty"`
	Ask            *IssueTreeAsk       `json:"ask,omitempty"`
	Check          *IssueTreeCheck     `json:"check,omitempty"`
	Result         *CheckResult        `json:"result,omitempty"`
	Checks         *int                `json:"checks,omitempty"`
	Status         string              `json:"status,omitempty"`
	Memo           bool                `json:"memo,omitempty"`
	Issue          string              `json:"issue,omitempty"`
	ReadOnly       bool                `json:"read_only,omitempty"`
	Converted      *bool               `json:"converted,omitempty"`
	Documents      *IssueTreeDocuments `json:"documents,omitempty"`
}

// IssueTreeDecision retains the Decisions reader's payload and the uncertainty recorded on the
// decision node. A declined ask and an approval request carry no decision.
type IssueTreeDecision struct {
	Decision
	Uncertainty       *string          `json:"uncertainty"`
	UncertaintyReason *string          `json:"uncertainty_reason"`
	DecidedBy         *DecisionDecider `json:"decided_by"`
}

// DecisionDecider is a decision's decided_by: the node its decided_by tuple reaches, named by its
// store kind and id, and for a session the title it stamped, empty and left out of the answer for
// a person and for a session that never stamped one. The Decisions read answers it on each entry
// and the tree read on each decision payload.
type DecisionDecider struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Title string `json:"title,omitempty"`
}

// IssueTreeCheck retains the results reader's comparison and verdict. Its results are separate
// result nodes, each carrying the complete CheckResult once, under this check.
type IssueTreeCheck struct {
	TextSHA256      string          `json:"text_sha256"`
	ChangedVersion  int             `json:"changed_version"`
	ComparedWith    []CheckBasis    `json:"compared_with"`
	ComparedNothing string          `json:"compared_nothing,omitempty" enum:"no_pull_request_or_branch,repository_unreadable,read_failed,not_merged"`
	PassStands      CheckPassStands `json:"pass_stands"`
	CI              *CheckCI        `json:"ci,omitempty"`
}

// IssueTreeParent is the node a node of a tree read stands under, named so a page can draw it in
// one line without a second read.
type IssueTreeParent struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	Supertag  string `json:"supertag"`
	FirstLine string `json:"first_line"`
	Issue     string `json:"issue,omitempty"`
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
// and the node's position in the list GET /api/v1/artifacts/{id}/blocks answers for it.
type IssueTreeDocument struct {
	ArtifactID string `json:"artifact_id"`
	Slug       string `json:"slug"`
	Position   int    `json:"position"`
}

// IssueTreeAsk is an ask node's wording beside its question, which is the node's text, and its
// answer, as GET /api/v1/issues/{key}/decisions answers them on the ask's entry: the options its
// asker gave, its urgency and whether it takes more than one option; its answer state; and the
// answer's words, the options it selected, who answered and when, each null where the ask holds
// none, as on an open or a declined ask. Declined marks an ask the person declined to answer.
type IssueTreeAsk struct {
	Options      []AskOption    `json:"options" nullable:"false"`
	Urgency      string         `json:"urgency"`
	Multiple     bool           `json:"multiple"`
	AnswerState  string         `json:"answer_state"`
	Answer       *string        `json:"answer"`
	AnswerTree   DisplayTree    `json:"answer_tree,omitempty"`
	Selected     []string       `json:"selected"`
	AnsweredBy   *string        `json:"answered_by"`
	AnsweredAt   *time.Time     `json:"answered_at"`
	Declined     bool           `json:"declined"`
	Resolution   *AskResolution `json:"resolution"`
	DeclinedNote *string        `json:"declined_note"`
}
