package displaymodel

import "github.com/sjawhar/envoy/internal/dispatch/model"

type IssueCoverage struct {
	Issue          string                `json:"issue"`
	SpecArtifactID string                `json:"spec_artifact_id"`
	HasPlan        bool                  `json:"has_plan"`
	Requirements   []RequirementCoverage `json:"requirements"`
	Gaps           []string              `json:"gaps"`
}

type RequirementCoverage struct {
	BlockID   string            `json:"block_id"`
	Ref       string            `json:"ref"`
	Text      string            `json:"text"`
	TextTree  DisplayTree       `json:"text_tree,omitempty"`
	State     string            `json:"state,omitempty" enum:"live,gone,proposed,settled,overtaken"`
	Parent    *model.NodeParent `json:"parent,omitempty"`
	Checks    int               `json:"checks"`
	PlanTasks int               `json:"plan_tasks"`
	Gaps      []string          `json:"gaps"`
}
