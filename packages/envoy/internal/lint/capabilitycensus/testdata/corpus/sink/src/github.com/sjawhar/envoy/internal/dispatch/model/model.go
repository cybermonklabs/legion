// Package model stands in for the stored rows' types: a function that takes one decides on what a
// read of the stored rows loaded.
package model

import "time"

// Artifact is a stored artifact's row.
type Artifact struct {
	ID, Name, Path, Content, Answer string
	Updated                         time.Time
	Retired                         bool
}
