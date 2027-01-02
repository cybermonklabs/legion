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

// ArtifactUploadV2 is what an upload stored: the artifact's row as it stands after it, and the version
// that the upload wrote.
type ArtifactUploadV2 struct {
	Artifact ArtifactV2    `json:"artifact"`
	Version  model.Version `json:"version"`
}

// EditPreconditionError refuses a write whose precondition names a token that no longer stands. Current
// is what stands now.
type EditPreconditionError struct {
	Code            string                           `json:"code"`
	Current         EditPreconditionCurrent          `json:"current"`
	Error           string                           `json:"error"`
	Mismatches      []model.EditPreconditionMismatch `json:"mismatches"`
	UnguardedBlocks []model.EditBlockPrecondition    `json:"unguarded_blocks,omitempty"`
}

// EditPreconditionCurrent is the tokens that stand where a precondition named others, and the version
// that an upload would have replaced.
type EditPreconditionCurrent struct {
	Blocks   []model.EditBlockPrecondition `json:"blocks"`
	Document string                        `json:"document"`
	Version  *int                          `json:"version,omitempty"`
}

// DocumentWriteAdvice is the advice of a write to a document that no issue holds, or that says nothing
// of its issue.
type DocumentWriteAdvice struct {
	*DocumentBlocks
	*EditBlocks
	SupersededApproval   *SupersededApproval   `json:"superseded_approval,omitempty"`
	MovedApprovalRequest *MovedApprovalRequest `json:"moved_approval_request,omitempty"`
}
