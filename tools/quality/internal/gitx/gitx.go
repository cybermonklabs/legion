// Package gitx reads a change between two commits and makes the base side's worktree.
package gitx

// Change is one path a change adds, modifies, deletes or renames.
type Change struct {
	Status  byte   // 'A', 'M', 'D' or 'R'
	Path    string // the head path; for 'D', the base path
	OldPath string // for 'R' only
}
