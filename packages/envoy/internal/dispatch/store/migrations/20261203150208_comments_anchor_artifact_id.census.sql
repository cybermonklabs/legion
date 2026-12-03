-- 20261203150208 adds a nullable column with no default to comments, creates a plpgsql function
-- and creates a trigger on comments: it refuses and rewrites no row and reads none. Each statement
-- is a kind the census exempts from its table-size limit as catalog-only
-- (pgmigrate/exempt.go, catalogOnlyStatements: an alter table whose one subcommand adds a column
-- catalogOnlyColumn admits, a create function in plpgsql, and a create trigger), so comments may
-- be past that limit. The trigger runs only on later writes, and the rows stored before it are
-- filled at boot (store.FillCommentAnchorArtifacts), so this census counts nothing.
select 0;
