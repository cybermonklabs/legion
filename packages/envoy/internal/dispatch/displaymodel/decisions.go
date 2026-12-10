package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Decision is one decision node of an issue as decisionread.Decisions answers it, the one reader
// of a decision (plan H1): a `decision` block, Kind "agent" whoever decided it, or a person's
// answered ask, Kind "person"; Kind is the node's shape, and a block's decided_by names who
// decided it. Heading is the ask's question or the decision's first paragraph; Unsure is true
// where its uncertainty is `high`; Replaced, Kept and WaitingReview are read from the node.
// ChangedVersion and ChangedAt are the version that last changed its own words. TextSHA256 is the
// sum of Text, which a Keep carries back to say which text it agreed with. The Decisions read's
// `entries` and the Keep take their members from it, so it stays when the read's old `decisions`
// member, which answers it whole for one release, goes. Heading, TextTree and Unsure are that
// member's alone, and go with it.
type Decision struct {
	BlockID string `json:"block_id"`
	// kept for one release: compat-objects
	Heading string `json:"heading"`
	Ref     string `json:"ref"`
	Text    string `json:"text"`
	// TextTree is the ProseMirror tree Text is shown as, present only for a caller that sent
	// `Dispatch-Trees: 1`. A view that lays the decision out paragraph by paragraph takes those
	// paragraphs from this tree's own top-level blocks, so no reader splits the markdown again.
	// kept for one release: compat-objects
	TextTree   DisplayTree `json:"text_tree,omitempty"`
	TextSHA256 string      `json:"text_sha256"`
	Kind       string      `json:"kind"`
	// kept for one release: compat-objects
	Unsure         bool                 `json:"unsure"`
	Replaced       bool                 `json:"replaced"`
	Asks           []string             `json:"asks"`
	Links          []model.DecisionLink `json:"links"`
	ChangedVersion int                  `json:"changed_version"`
	ChangedAt      *time.Time           `json:"changed_at"`
	Kept           *model.DecisionKeep  `json:"kept"`
	WaitingReview  bool                 `json:"waiting_review"`
	// TextMath is the grammar Text is written in: for a `decision` block, the grammar the render
	// of its own words wrote (decisionread's ownWords), which can differ from the stamp of the
	// version its words were read off and from this build's input grammar; false for an ask, whose
	// Text is its authored question, drawn in the input grammar. No wire shape carries it: the
	// Decisions read draws Text's tree by it.
	TextMath bool `json:"-"`
	// NodeKind and NodeID name the node a decision node's read answered this for
	// (decisionread.Decisions): an ask's own node, or a decision's block node. No wire shape
	// carries them; a caller that asked for several decisions finds each one by them.
	NodeKind string `json:"-"`
	NodeID   string `json:"-"`
}
