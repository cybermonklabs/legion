package displaymodel

// IndexOwed names the documents that an answer counted or listed blocks of while the block index did
// not hold their newest version yet, so the answer can be of an earlier text of each. More counts the
// documents that Documents leaves out.
type IndexOwed struct {
	Documents []IndexOwedDocument `json:"documents" nullable:"false"`
	More      int                 `json:"more,omitempty"`
}

type IndexOwedDocument struct {
	ArtifactID string `json:"artifact_id"`
	Issue      string `json:"issue"`
	Slug       string `json:"slug"`
}

type IssueCoverage struct {
	Issue          string                `json:"issue"`
	SpecArtifactID string                `json:"spec_artifact_id"`
	HasPlan        bool                  `json:"has_plan"`
	Requirements   []RequirementCoverage `json:"requirements"`
	Gaps           []string              `json:"gaps"`
	IndexOwed      *IndexOwed            `json:"index_owed,omitempty"`
}

// RequirementCoverage is one requirement of an issue's spec as the coverage read gives it.
// DescendantChecks is each check of the Verification document of an issue below the issue that
// serves the requirement, as documentkit.ServedBelow gives it, absent where it holds none.
type RequirementCoverage struct {
	BlockID          string                  `json:"block_id"`
	Ref              string                  `json:"ref"`
	Text             string                  `json:"text"`
	TextTree         DisplayTree             `json:"text_tree,omitempty"`
	State            string                  `json:"state,omitempty" enum:"live,gone,proposed,settled,overtaken"`
	Checks           int                     `json:"checks"`
	PlanTasks        int                     `json:"plan_tasks"`
	Gaps             []string                `json:"gaps"`
	DescendantChecks []IssueTreeServingCheck `json:"served_by_descendants,omitempty"`
}
