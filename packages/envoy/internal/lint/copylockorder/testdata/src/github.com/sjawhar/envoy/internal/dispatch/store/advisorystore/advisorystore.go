// Package advisorystore stands in for the advisory lock registry: the take of a project's copy
// lock.
package advisorystore

// Take is one take of a row's lock.
type Take struct{ project string }

// LockProjectCopies is the take of a project's copy lock.
func LockProjectCopies(project string) Take { return Take{project: project} }

// Exec sends the take.
func (t Take) Exec() error { return nil }
