package displaymodel

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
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
	Unsure         bool                 `json:"unsure"`
	Replaced       bool                 `json:"replaced"`
	Asks           []string             `json:"asks"`
	Links          []model.DecisionLink `json:"links"`
	ChangedVersion int                  `json:"changed_version"`
	ChangedAt      *time.Time           `json:"changed_at"`
	Kept           *model.DecisionKeep  `json:"kept"`
	WaitingReview  bool                 `json:"waiting_review"`
	NodeKind       string               `json:"-"`
	NodeID         string               `json:"-"`
	model.NamedDocument
}
