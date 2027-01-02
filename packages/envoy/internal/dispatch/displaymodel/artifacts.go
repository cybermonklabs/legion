package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ArtifactV2 is a document, a file or an image as /api/v2 shows it.
type ArtifactV2 struct {
	ID                string                    `json:"id"`
	IssueKey          *string                   `json:"issue_key"`
	Project           string                    `json:"project"`
	SessionID         *string                   `json:"session_id"`
	RefKey            string                    `json:"ref_key"`
	Slug              string                    `json:"slug"`
	Name              string                    `json:"name"`
	Kind              string                    `json:"kind"`
	Primary           bool                      `json:"primary"`
	Role              string                    `json:"role,omitempty"`
	CreatedBy         model.Actor               `json:"created_by"`
	CreatedAt         time.Time                 `json:"created_at"`
	Retired           bool                      `json:"retired,omitempty"`
	DeletedAt         *time.Time                `json:"deleted_at,omitempty"`
	DeletedBy         *model.Actor              `json:"deleted_by,omitempty"`
	LatestVersion     *int                      `json:"latest_version"`
	LatestVersionAt   *time.Time                `json:"latest_version_at"`
	LatestVersionSize *int                      `json:"latest_version_size"`
	VersionCount      int                       `json:"version_count"`
	Approval          *ArtifactApprovalWithTree `json:"approval,omitempty"`
	Markdown          *string                   `json:"markdown,omitempty"`
	MarkdownTree      DisplayTree               `json:"markdown_tree,omitempty"`
	Token             *string                   `json:"token,omitempty"`
	DeleteCount       *int64                    `json:"delete_count,omitempty"`
	Version           *int                      `json:"version,omitempty"`
	Unsettled         *bool                     `json:"unsettled"`
	Asks              []TextAskWithTrees        `json:"asks,omitzero"`
	Blocks            *[]model.ArtifactBlock    `json:"blocks,omitempty"`
}

// CarriesContents reports whether the row holds some of what its document says, and not only facts
// about the document.
func (row ArtifactV2) CarriesContents() bool { return row.Markdown != nil || row.Blocks != nil }
