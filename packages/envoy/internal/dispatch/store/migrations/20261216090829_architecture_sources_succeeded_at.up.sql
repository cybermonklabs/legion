-- When the importer last recorded a successful sync of the source, whatever started it. Each
-- successful sync writes it in the same statement as last_sync_at, so the two are equal while that
-- sync is the source's latest; a failed import and a save of the source write last_sync_at alone
-- and so move it away. The leased import pass skips a source whose two are equal and under an hour
-- old (architecture.Importer.ListDue).
-- A nullable timestamptz with no default and no constraint is a catalog change that rewrites no
-- row. The release before neither reads nor writes it, and each of its writes of a sync or a save
-- sets last_sync_at alone, so the pass reads a source that release wrote as it did before.
-- An image rollback leaves this additive column in place; no down migration is needed.
alter table architecture_sources add column succeeded_at timestamptz;
