package displaymodel

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
	wiredoc "github.com/sjawhar/envoy/dispatchwire/documents"
)

type ArtifactApprovalWithTree = wiredoc.ArtifactApprovalWithTree[model.Actor, model.AskApprovalDocument, DisplayTree]

type ApprovalGateLine struct {
	Step       string                    `json:"step,omitempty"`
	ArtifactID *string                   `json:"artifact_id"`
	Approval   *ArtifactApprovalWithTree `json:"approval"`
}
