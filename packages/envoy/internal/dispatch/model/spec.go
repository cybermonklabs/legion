package model

import "time"

// SpecSource is one repository whose approved spec a project holds (D5 of the work-units plan).
// Repo is `owner/name`, lower-cased as a repository mapping stores it; Branch is the branch whose
// files The Spec of the repository is read from; Enabled is whether the source is on.
type SpecSource struct {
	Project   string    `json:"project"`
	Repo      string    `json:"repo"`
	Branch    string    `json:"branch"`
	Enabled   bool      `json:"enabled"`
	CreatedBy Actor     `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}
