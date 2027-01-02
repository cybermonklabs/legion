package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type Decision struct {
	BlockID string `json:"block_id"`
	// kept for one release: compat-objects
	Heading string `json:"heading"`
	Ref     string `json:"ref"`
	Text    string `json:"text"`
	// kept for one release: compat-objects
	TextTree   DisplayTree `json:"text_tree,omitempty"`
	TextSHA256 string      `json:"text_sha256"`
	Kind       string      `json:"kind"`
	// kept for one release: compat-objects
	Unsure         bool                `json:"unsure"`
	Replaced       bool                `json:"replaced"`
	Asks           []string            `json:"asks"`
	Links          []DecisionLink      `json:"links"`
	ChangedVersion int                 `json:"changed_version"`
	ChangedAt      *time.Time          `json:"changed_at"`
	Kept           *model.DecisionKeep `json:"kept"`
	WaitingReview  bool                `json:"waiting_review"`
	NodeKind       string              `json:"-"`
	NodeID         string              `json:"-"`
	model.NamedDocument
}

// DecisionLink is one link from a decision to a spec node it shaped: its `shaped` tuple
// (internal/dispatch/decisionread). FromBlock is the decision's own block, To the node it names,
// CreatedVersion and CreatedAt when the tuple was written, Event the event that wrote it, and
// TextChangedEvent and TextChangedAt the event and the time that wrote the version the node's text
// last changed in; the three are absent where the store holds none. Stale says the decision's own
// words changed after the tuple was written, and the node's text has not changed since the
// decision's did. ChangedSinceTie is the other fact: the node's text changed after the tuple was
// written. ToArtifactID is the document that holds the node, "" where none does that the reader sees:
// To then holds the address that the decision gives, and nothing else of the node.
type DecisionLink struct {
	FromBlock        string            `json:"from_block"`
	To               GraphNodeWithTree `json:"to"`
	ToArtifactID     string            `json:"-"`
	CreatedVersion   int               `json:"created_version"`
	CreatedAt        time.Time         `json:"created_at"`
	Stale            bool              `json:"stale"`
	ChangedSinceTie  bool              `json:"changed_since_tie"`
	Event            *int64            `json:"event,omitempty"`
	TextChangedEvent *int64            `json:"text_changed_event,omitempty"`
	TextChangedAt    *time.Time        `json:"text_changed_at,omitempty"`
}

// GraphNodeWithTree is a graph node with the display tree of its text.
type GraphNodeWithTree struct {
	model.GraphNode
	TextTree DisplayTree `json:"text_tree,omitempty"`
}
