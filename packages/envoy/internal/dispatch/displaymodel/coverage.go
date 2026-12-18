package displaymodel

// IssueCoverage is what each requirement of an issue's spec lacks: the requirements the spec
// marks, in document order, and one Gaps line per gap, which `dispatch read --issue` prints
// after `Coverage: `. HasPlan says whether the issue has a plan document; before it has one, a
// requirement with no plan task is no gap.
// Nothing is ever refused for a gap.
type IssueCoverage struct {
	Issue          string                `json:"issue"`
	SpecArtifactID string                `json:"spec_artifact_id"`
	HasPlan        bool                  `json:"has_plan"`
	Requirements   []RequirementCoverage `json:"requirements"`
	Gaps           []string              `json:"gaps"`
}

// RequirementCoverage is one `requirement` block of an issue's spec and what serves it: the
// `check` and `plan_task` blocks of any document of that issue or of any descendant issue, at
// any status, that name it in `serves`, but for a block at node state proposed, which is a
// question still open and serves nothing yet. Gaps is this requirement's own gap lines, the ones
// IssueCoverage.Gaps carries for it, so a reader draws them beside the requirement without
// parsing the sentence back. Text and TextTree are the requirement's words as a CheckBlock's
// are: the words, where a bare URL or an autolink to one keeps its host and path without the
// scheme, any other Markdown link keeps only its words and each dispatch:// address stays as
// written, and the block's whole content as a tree. State is the node state the store holds for
// the requirement's block (graphstore.NodeStates), live where it holds no row: a requirement at
// proposed is a question still open, which raises no gap (spec requirement r-proposed). A server
// of the release before answers no State during a roll, so the OpenAPI document marks it optional
// (`omitempty`, which drops no State of this build, every requirement holding one) and a reader
// takes a requirement that carries none as live.
type RequirementCoverage struct {
	BlockID   string      `json:"block_id"`
	Ref       string      `json:"ref"`
	Text      string      `json:"text"`
	TextTree  DisplayTree `json:"text_tree,omitempty"`
	State     string      `json:"state,omitempty" enum:"live,gone,proposed,settled,overtaken"`
	Checks    int         `json:"checks"`
	PlanTasks int         `json:"plan_tasks"`
	Gaps      []string    `json:"gaps"`
}
