package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// IssueChild is a child issue's display projection. TitleTree is present only for a reader that
// sent Dispatch-Trees: 1.
type IssueChild struct {
	Key           string               `json:"key"`
	Title         string               `json:"title"`
	TitleTree     DisplayTree          `json:"title_tree,omitempty"`
	Status        string               `json:"status"`
	SubtreeDone   int                  `json:"subtree_done"`
	SubtreeTotal  int                  `json:"subtree_total"`
	ActiveAt      time.Time            `json:"active_at"`
	ExternalLinks []model.ExternalLink `json:"external_links"`
	Needs         []string             `json:"needs,omitempty"`
	Blockers      []IssueBlocker       `json:"blockers" nullable:"false"`
	Claim         *model.IssueClaim    `json:"claim,omitempty"`
}

// IssueBlocker is the detail projection of an issue a child waits on. TitleTree uses the issue
// title's display mode and is present only for a reader that sent Dispatch-Trees: 1.
type IssueBlocker struct {
	Key       string      `json:"key"`
	Title     string      `json:"title"`
	TitleTree DisplayTree `json:"title_tree,omitempty"`
	Status    string      `json:"status"`
}
