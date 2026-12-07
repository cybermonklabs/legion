package model

import (
	"encoding/json"
	"errors"
	"time"
)

// HistoricalIssueTreeRead is the issue tree of one view at a stored version of the view's
// document, as `GET /api/v1/issues/{key}/tree?view=<view>&v=<n>` is to answer it: the historical
// tree contract, which packages/contracts/src/dispatch-api-history.ts defines. No route answers it
// yet: the tree route serves it in a later change, and this build defines its shape alone.
//
// It is written in full and then each member the version's records cannot give is taken out of
// the encoded answer (asof.OmitAbsent) and named, by its concrete RFC 6901 pointer, in
// Dispatch-As-Of-Absent (contracts.DispatchAsOfAbsentHeader): `/nodes/2/rank`, never a pointer
// with `*`. A member that does not apply to its object is left out and named nowhere. null, false,
// 0, "" and [] keep their meaning of a known value, never an unknown one. The api package's
// historicalTreeShapes says, for every member of every object below, whether it is always there,
// may be unknown, may not apply, may be either, or is excluded, a member of a reused Go type that
// the contract never carries, and why.
//
// Issue is the issue read, View its view and Version the version of the view's document the
// answer reads, never today's. Converted and Tree are false and null for a version read before its
// owner moved to the node store. History says what the version records (HistoricalTreeHistory);
// every such answer carries it, and no answer of the head does. ViewOf is the ancestor the issue
// is a view of, null where it is none. Documents is the issue's role documents at the version.
// Nodes is the version's parsed blocks and the records its membership rules admit, never a block
// left out and never a candidate they cannot decide. DocumentNodes does not apply to an answer of
// a view. Tuples is every relation between two returned nodes. Cursor is where the next page
// starts, null on the last. Remaining is the exact count of nodes after the page, beside a cursor
// only, and unknown where the membership is incomplete. CommentsBefore is the position of the
// oldest comment of the page where older admitted comments remain, `<made_at>,<id>`, and null
// only where the comments are complete and none remains.
type HistoricalIssueTreeRead struct {
	Issue          string                       `json:"issue"`
	View           string                       `json:"view"`
	Version        int                          `json:"version"`
	Converted      bool                         `json:"converted"`
	Tree           *string                      `json:"tree"`
	History        HistoricalTreeHistory        `json:"history"`
	ViewOf         *string                      `json:"view_of"`
	Documents      *HistoricalTreeDocuments     `json:"documents"`
	Nodes          []HistoricalTreeNode         `json:"nodes"`
	DocumentNodes  []HistoricalTreeDocumentNode `json:"document_nodes,omitzero"`
	Tuples         []HistoricalTreeTuple        `json:"tuples"`
	Cursor         *string                      `json:"cursor"`
	Remaining      *int                         `json:"remaining,omitempty"`
	CommentsBefore *string                      `json:"comments_before"`
}

// HistoricalTreeHistory is what an answer at a version says the version records, each member one
// of the closed values packages/contracts names (contracts.HistoricalTreeContent*,
// contracts.HistoricalTreeBoundary* and contracts.HistoricalTreeMembership*).
//
// Content is the type of content the version row records, read from that row alone: markdown,
// parsed into blocks, "" an empty document; file, a byte version, whose bytes are never fetched or
// parsed; missing, a row holding no markdown, no bytes and no hash, whose type nothing records;
// nodes, a version of the node store, read at its commit position. Boundary is recording_event
// where the version's own recording event exists, none where no event recorded it, and
// commit_position for a version of the node store. Membership is incomplete where a candidate
// record the reader may see can be neither admitted nor excluded; Incomplete then names each part
// and reason once, sorted by part and then by reason, and it is [] exactly where Membership is
// complete.
type HistoricalTreeHistory struct {
	Content    string                     `json:"content"`
	Boundary   string                     `json:"boundary"`
	Membership string                     `json:"membership"`
	Incomplete []HistoricalTreeIncomplete `json:"incomplete"`
}

// HistoricalTreeIncomplete is one part of an answer whose membership is incomplete, and why
// (contracts.HistoricalTreePart* and contracts.HistoricalTreeReason*).
type HistoricalTreeIncomplete struct {
	Part   string `json:"part"`
	Reason string `json:"reason"`
}

// HistoricalTreeDocuments is an issue's spec, Verification and plan documents at the version, by
// artifact id, each null where the issue held none.
type HistoricalTreeDocuments struct {
	Spec         *string `json:"spec"`
	Verification *string `json:"verification"`
	Plan         *string `json:"plan"`
}

// HistoricalTreeDocumentNode is one document of the read with no view: its id, its slug and the
// number of blocks its pinned version holds.
type HistoricalTreeDocumentNode struct {
	ArtifactID string `json:"artifact_id"`
	Slug       string `json:"slug"`
	BlockCount int    `json:"block_count"`
}

// HistoricalTreeTuple is one relation between two returned nodes, each end named by its store
// kind and id, never by a block's local id.
type HistoricalTreeTuple struct {
	Kind string            `json:"kind"`
	From HistoricalTreeEnd `json:"from"`
	To   HistoricalTreeEnd `json:"to"`
}

// HistoricalTreeEnd names a node by its store kind and id.
type HistoricalTreeEnd struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// HistoricalTreeNode is one node of an answer at a version.
//
// ID is the node's store id, or, for a block whose saved id does not name it alone, the
// projection-only identity docs.BuildLegacySourceView gives it (contracts.HistoryIdentityRule,
// the document, the version and the block's path), which holds no `#` and names no node a write
// can reach; BlockID is the block's id within its version, apart from ID. Issue names the issue a
// node belongs to where that is not the issue read, and ReadOnly marks such a node of an issue
// under the one read. Role is the node's place in the answer: query, context or tree. Parent is the
// nearest ancestor the reader may see, null for a known root or a context node with none. Rank,
// PlacementSeq, Author, State, Visibility and MadeAt are the node's own records at the version;
// a version's authors are no block's, and a block of the version is no proof of its state.
// EditedAt, DeletedAt and DeletedBy are a post's marks. Attributes is the node's whole value map
// at the version, but its rank and its text. Text is its words, and TextTree their display tree,
// only for a caller that sent `Dispatch-Trees: 1`. The members after it carry what a kind of node
// answers, and do not apply to any other kind; an issue node carries the issue's own members
// (HistoricalTreeIssue).
type HistoricalTreeNode struct {
	Kind           string                     `json:"kind"`
	ID             string                     `json:"id"`
	BlockID        string                     `json:"block_id,omitempty"`
	Supertag       string                     `json:"supertag"`
	Issue          string                     `json:"issue,omitempty"`
	ReadOnly       bool                       `json:"read_only,omitempty"`
	Role           string                     `json:"role"`
	Parent         *HistoricalTreeParent      `json:"parent"`
	Rank           *string                    `json:"rank"`
	PlacementSeq   *int64                     `json:"placement_seq"`
	Author         []Actor                    `json:"author"`
	State          string                     `json:"state"`
	Visibility     string                     `json:"visibility"`
	MadeAt         *time.Time                 `json:"made_at"`
	EditedAt       *time.Time                 `json:"edited_at,omitempty"`
	DeletedAt      *time.Time                 `json:"deleted_at,omitempty"`
	DeletedBy      *Actor                     `json:"deleted_by,omitempty"`
	Attributes     map[string]string          `json:"attributes"`
	Text           string                     `json:"text"`
	TextTree       DisplayTree                `json:"text_tree,omitempty"`
	NoConversation bool                       `json:"no_conversation,omitempty"`
	Document       *HistoricalTreeDocument    `json:"document,omitempty"`
	Ask            *HistoricalTreeAsk         `json:"ask,omitempty"`
	Decision       *HistoricalTreeDecision    `json:"decision,omitempty"`
	Result         *HistoricalTreeResult      `json:"result,omitempty"`
	Check          *HistoricalTreeCheck       `json:"check,omitempty"`
	Plan           *HistoricalTreePlan        `json:"plan,omitempty"`
	Checks         *int                       `json:"checks,omitempty"`
	Title          *string                    `json:"title,omitempty"`
	Anchor         *HistoricalTreeAnchor      `json:"anchor,omitempty"`
	BlockAnchor    *HistoricalTreeBlockAnchor `json:"block_anchor,omitempty"`
	*HistoricalTreeIssue
}

// HistoricalTreeIssue is what an issue node answers of its issue at the version, as the answer
// answers the issue read (HistoricalIssueTreeRead): no other node carries it.
type HistoricalTreeIssue struct {
	Converted bool                     `json:"converted"`
	Tree      *string                  `json:"tree"`
	ViewOf    *string                  `json:"view_of"`
	Documents *HistoricalTreeDocuments `json:"documents"`
}

// HistoricalTreeParent is the node a node stands under, named so a page draws it in one line: its
// store kind and id, its supertag, the first line of its own words at the version, and its issue
// where that is not the issue read.
type HistoricalTreeParent struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	Supertag  string `json:"supertag"`
	FirstLine string `json:"first_line"`
	Issue     string `json:"issue,omitempty"`
}

// HistoricalTreeDocument is where a block of a role document stands in the version: the
// document's id and slug, and the block's zero-based position in the version's block list.
type HistoricalTreeDocument struct {
	ArtifactID string `json:"artifact_id"`
	Slug       string `json:"slug"`
	Position   int    `json:"position"`
}

// HistoricalTreeAsk is an ask's wording and its answered state at the version, its question
// being the node's text. Answer, Selected, AnsweredBy and AnsweredAt are null on an ask the
// version proves open or declined; AnswerTree is the answer's display tree, only where it holds
// an answer's words.
type HistoricalTreeAsk struct {
	Options    []AskOption `json:"options"`
	Urgency    string      `json:"urgency"`
	Multiple   bool        `json:"multiple"`
	Answer     *string     `json:"answer"`
	AnswerTree DisplayTree `json:"answer_tree,omitempty"`
	Selected   []string    `json:"selected"`
	AnsweredBy *string     `json:"answered_by"`
	AnsweredAt *time.Time  `json:"answered_at"`
}

// HistoricalTreeDecision is the decision a decision block, or an ask a person answered, is at the
// version: every member of the decisions read's Decision, and the decision's uncertainty, the
// reason for it, and the comment it waits on, each null where the version holds none.
type HistoricalTreeDecision struct {
	Decision
	Uncertainty       *string                      `json:"uncertainty"`
	UncertaintyReason *string                      `json:"uncertainty_reason"`
	WaitingChange     *HistoricalTreeWaitingChange `json:"waiting_change"`
}

// HistoricalTreeWaitingChange is the comment a decision waits on at the version: its id and when
// it was made.
type HistoricalTreeWaitingChange struct {
	CommentID string    `json:"comment_id"`
	CreatedAt time.Time `json:"created_at"`
}

// HistoricalTreeResult is a result's immutable record at the version: its verdict, its
// retraction where one is recorded within the version's cut, and the check's version and text sum
// when it was recorded.
type HistoricalTreeResult struct {
	Verdict      string                `json:"verdict"`
	Retracted    *CheckResultRetracted `json:"retracted,omitempty"`
	CheckVersion int                   `json:"check_version"`
	CheckSHA256  string                `json:"check_sha256"`
}

// HistoricalTreeCheck is a check's words at the version: the sum of its exact text and the
// version they last changed in.
type HistoricalTreeCheck struct {
	TextSHA256     string `json:"text_sha256"`
	ChangedVersion int    `json:"changed_version"`
}

// HistoricalTreePlan is what the plan view answers of a node at the version: its place in the one
// order, null for a node in a cycle or overtaken; the nodes it needs; its size, left out where its
// author gave none; its skills and docs, each [] where it names none; whether it stands in a
// cycle; and, for an issue, its two halves, each a plan of its own.
type HistoricalTreePlan struct {
	Position *int                 `json:"position"`
	Needs    []HistoricalTreeNeed `json:"needs"`
	Size     string               `json:"size,omitempty"`
	Skills   []string             `json:"skills"`
	Docs     []string             `json:"docs"`
	Cycle    bool                 `json:"cycle"`
	Start    *HistoricalTreePlan  `json:"start,omitempty"`
	Done     *HistoricalTreePlan  `json:"done,omitempty"`
}

// HistoricalTreeNeed is one node a plan node needs: a plan node by its store kind and id, or an
// issue by its key and the half (`start` or `done`) the wait reaches.
type HistoricalTreeNeed struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Half string `json:"half,omitempty"`
}

// HistoricalTreeAnchor is a comment's anchor at the version, in one of two forms: an anchor on a
// document's text (Document) or on a node's (Node). Exactly one is set, and the anchor is written
// as that form alone.
type HistoricalTreeAnchor struct {
	Document *HistoricalTreeDocumentAnchor `json:"-"`
	Node     *HistoricalTreeNodeAnchor     `json:"-"`
}

// errHistoricalTreeAnchorForm is an anchor that sets no form, or both.
var errHistoricalTreeAnchorForm = errors.New("a historical tree anchor holds exactly one form, a document's or a node's")

// MarshalJSON writes the one form the anchor holds.
func (a HistoricalTreeAnchor) MarshalJSON() ([]byte, error) {
	switch {
	case a.Document != nil && a.Node == nil:
		return json.Marshal(a.Document)
	case a.Node != nil && a.Document == nil:
		return json.Marshal(a.Node)
	}
	return nil, errHistoricalTreeAnchorForm
}

// HistoricalTreeDocumentAnchor is an anchor on a document's text as the comment stored it,
// pinned to a version: the six members of the default anchor (Anchor), and beside them the
// zero-based occurrence of its quote in the plain words of the node the comment stands under,
// where the version's saved mark gives it, and, for an orphaned anchor, the node of the nearest
// typed block that held its block. The default anchor of every other read never carries the two.
type HistoricalTreeDocumentAnchor struct {
	ArtifactID      string  `json:"artifact_id"`
	BlockID         *string `json:"block_id"`
	MarkID          string  `json:"mark_id"`
	Version         int     `json:"version"`
	Quote           string  `json:"quote"`
	Orphaned        bool    `json:"orphaned"`
	Occurrence      *int    `json:"occurrence,omitempty"`
	ContainerNodeID string  `json:"container_node_id,omitempty"`
}

// HistoricalTreeNodeAnchor is an anchor on a node's text: the node, its quote, the occurrence of
// the quote in the node's words, whether the quoted words left them, and, for a reader that opted
// in, the segments the quote covers.
type HistoricalTreeNodeAnchor struct {
	Node       HistoricalTreeAnchorNode `json:"node"`
	Quote      string                   `json:"quote"`
	Occurrence int                      `json:"occurrence"`
	Orphaned   bool                     `json:"orphaned"`
	Segments   []HistoricalTreeSegment  `json:"segments,omitzero"`
}

// HistoricalTreeAnchorNode is the node a node anchor names: its store kind and id, and its node
// state at the version.
type HistoricalTreeAnchorNode struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	State string `json:"state"`
}

// HistoricalTreeSegment is one contiguous run a quote covers in one block: the block's store id and
// the run's UTF-16 range [From, To) in that block's plain words.
type HistoricalTreeSegment struct {
	Block string `json:"block"`
	From  int    `json:"from"`
	To    int    `json:"to"`
}

// HistoricalTreeBlockAnchor is the block an ask's pinned anchor names: its document and the
// block's id in that document.
type HistoricalTreeBlockAnchor struct {
	ArtifactID string `json:"artifact_id"`
	BlockID    string `json:"block_id"`
}
