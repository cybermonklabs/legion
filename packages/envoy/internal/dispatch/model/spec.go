package model

import "time"

// SpecSource is one repository whose approved spec a project holds. Repo is `owner/name`,
// lower-cased as a repository mapping stores it; Branch is the branch whose files The Spec of the
// repository is read from; Enabled is true on every source, since a source stays on until it is
// removed, as an architecture source does.
type SpecSource struct {
	Project   string    `json:"project"`
	Repo      string    `json:"repo"`
	Branch    string    `json:"branch"`
	Enabled   bool      `json:"enabled"`
	CreatedBy Actor     `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// SpecComparison is the comparison of the spec files of one commit pushed to a spec source of a
// project with that source's approved spec as it is at the read: the branch the commit was first
// pushed to and the commit the change is compared from, whether the comparison passes, each
// problem of the files that stopped the comparison (unparsed), each node of the files in a text
// the approved spec never held (problems), each node of the current approved spec the files do not
// hold at its current text (not_current), each node the files hold although the approved spec
// removed it (removed), and each statement the change writes (written). It passes exactly when
// unparsed and problems are empty. Each list is [] when it holds nothing.
type SpecComparison struct {
	Project    string               `json:"project"`
	Repo       string               `json:"repo"`
	Commit     string               `json:"commit"`
	Branch     string               `json:"branch"`
	Base       string               `json:"base"`
	Passes     bool                 `json:"passes"`
	Unparsed   []SpecFileProblem    `json:"unparsed"`
	Problems   []SpecFileProblem    `json:"problems"`
	NotCurrent []SpecNodeNotCurrent `json:"not_current"`
	Removed    []string             `json:"removed"`
	Written    []string             `json:"written"`
}

// SpecFileProblem is one problem of the spec files: the file's path in the repository, the line,
// the node ("-" for none), the rule and its words.
type SpecFileProblem struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Node   string `json:"node"`
	Rule   string `json:"rule"`
	Detail string `json:"detail"`
}

// SpecNodeNotCurrent is one node of the current approved spec that the files do not hold at its
// current text: its kind (statement, check, component or interface), its id, the approved version
// the files hold (0 for none) and the current version.
type SpecNodeNotCurrent struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Held    int    `json:"held"`
	Current int    `json:"current"`
}
