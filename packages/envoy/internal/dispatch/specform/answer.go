package specform

// SpecFormFinding is one text that breaks the form of The Spec, in the version of the document that
// holds it.
type SpecFormFinding struct {
	Document   string `json:"document"`
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
	Finding
}

// SpecFormTerm is one term of a root's list, with the approved version that defines it.
type SpecFormTerm struct {
	Term       string `json:"term"`
	Definition string `json:"definition"`
	Document   string `json:"document"`
	Version    int    `json:"version"`
	Issue      string `json:"issue"`
}

// SpecFormUnread is one approved version under a root that Dispatch could not read while it made the
// root's list of terms.
type SpecFormUnread struct {
	Document   string `json:"document"`
	ArtifactID string `json:"artifact_id"`
	Issue      string `json:"issue"`
	Version    int    `json:"version"`
	Line       string `json:"line"`
}

// SpecFormList is a root's list of terms, with the approved versions that it lacks.
type SpecFormList struct {
	Terms  []SpecFormTerm   `json:"terms"`
	Unread []SpecFormUnread `json:"unread"`
}

// SpecFormRead is the form of The Spec in one version of a document.
type SpecFormRead struct {
	ArtifactID      string            `json:"artifact_id"`
	Name            string            `json:"name"`
	Version         int               `json:"version"`
	InScope         bool              `json:"in_scope"`
	Scope           string            `json:"scope"`
	Plays           string            `json:"plays"`
	Root            *string           `json:"root"`
	Texts           map[Kind]int      `json:"texts"`
	Findings        []SpecFormFinding `json:"findings"`
	FindingsTotal   int               `json:"findings_total"`
	FindingLines    []string          `json:"finding_lines"`
	SpecFormList    `dispatch:"private"`
	RefusesApproval bool `json:"refuses_approval"`
}
