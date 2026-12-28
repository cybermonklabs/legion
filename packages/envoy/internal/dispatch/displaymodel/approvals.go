package displaymodel

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

type ArtifactApprovalWithTree struct {
	model.ArtifactApproval
	ReasonTree DisplayTree `json:"reason_tree,omitempty"`
}

type ApprovalGateLine struct {
	Step       string                    `json:"step,omitempty"`
	ArtifactID *string                   `json:"artifact_id"`
	Approval   *ArtifactApprovalWithTree `json:"approval"`
}
