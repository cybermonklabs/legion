// Package advisorystore stands in for the registry, whose files spell each lock.
package advisorystore

const projectCopiesSQL = `select pg_advisory_xact_lock($1, hashtext($2))` // allowed: the registry holds the locks
