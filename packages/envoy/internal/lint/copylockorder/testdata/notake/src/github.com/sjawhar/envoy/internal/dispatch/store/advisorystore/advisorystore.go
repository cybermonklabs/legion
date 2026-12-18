// Package advisorystore stands in for an advisory lock registry that declares no take of the copy
// lock under the name the rule reads.
package advisorystore

// Take is one take of a row's lock.
type Take struct{ project string }

// LockCopies takes the copy lock under a name the rule does not know.
func LockCopies(project string) Take { return Take{project: project} }

// Exec sends the take.
func (t Take) Exec() error { return nil }
