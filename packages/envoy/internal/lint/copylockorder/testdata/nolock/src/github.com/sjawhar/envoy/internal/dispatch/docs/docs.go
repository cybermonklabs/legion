// Package docs declares no projectCopiesLock, so the rule cannot tell the copy lock.
package docs

const projectCopies = `select pg_advisory_xact_lock($1, hashtext($2))`

func exec(statement string) error { return nil }

func Settle() error { return exec(projectCopies) }
