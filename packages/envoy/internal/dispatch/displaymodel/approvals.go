package displaymodel

import "github.com/sjawhar/envoy/internal/dispatch/model"

// ArtifactApprovalWithTree is an approval read with the display tree of its review's reason.
// model.ArtifactApproval itself is also an event payload and must carry no tree field.
type ArtifactApprovalWithTree struct {
	model.ArtifactApproval
	ReasonTree DisplayTree `json:"reason_tree,omitempty"`
}

// ApprovalGateLine names a step of an issue's approval gate and the document for it.
// A primary-document-only gate has no step name. A missing document has null artifact_id
// and approval.
type ApprovalGateLine struct {
	Step       string                    `json:"step,omitempty"`
	ArtifactID *string                   `json:"artifact_id"`
	Approval   *ArtifactApprovalWithTree `json:"approval"`
}
