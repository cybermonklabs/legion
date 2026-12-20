// Package docs takes its copy lock with a statement that is no advisory lock's, whose text the
// program summary does not keep.
package docs

const projectCopiesLock = `select lock_project_copies($1)`

func exec(statement string) error { return nil }

func Settle() error { return exec(projectCopiesLock) }
