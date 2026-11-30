package model

import "time"

// SpecSource is one repository whose approved spec a project holds
// (dispatch://INFRA-3577/artifact/work-units-plan-md). Repo is `owner/name`, lower-cased as a
// repository mapping stores it; Branch is the branch whose files The Spec of the repository is
// read from; Enabled is true on every source, since a source stays on until it is removed, as an
// architecture source does.
type SpecSource struct {
	Project   string    `json:"project"`
	Repo      string    `json:"repo"`
	Branch    string    `json:"branch"`
	Enabled   bool      `json:"enabled"`
	CreatedBy Actor     `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}
