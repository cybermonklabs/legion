// Package docs reaches no advisory lock registry, so the rule cannot tell the copy lock.
package docs

func exec(statement string) error { return nil }

func Settle() error { return exec(`select pg_advisory_xact_lock($1, hashtext($2))`) }
