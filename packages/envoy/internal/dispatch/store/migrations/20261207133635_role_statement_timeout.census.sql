-- This migration gives its role a default statement_timeout in this database and touches no
-- table, so it refuses and rewrites no row. Its DO block stops the census's catalog reads, for
-- itself and for every later migration pending in the same deploy, and takes those migrations'
-- exemptions ("Pre-deploy census" in cmd/dispatch/README.md): a later migration that needs one,
-- such as a concurrent index on a table above the census's limit, is judged on size while this
-- one is pending, so it ships in a release deployed after this one's.
select 0;
