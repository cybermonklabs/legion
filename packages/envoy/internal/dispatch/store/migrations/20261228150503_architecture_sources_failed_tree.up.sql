-- The architecture tree whose notes the source's latest sync refused for what they hold, so that a
-- later sync of the unchanged tree, in any process of the build that refused it, records the same
-- failure without reading the notes again. failed_tree_sha is the SHA of the tree
-- (.dispatch/architecture at the commit); failed_tree_kind is 'parse' where notes.Parse refused
-- the notes, or 'file_too_large' or 'set_too_large' where a note or the set is over its limit;
-- failed_tree_build is the commit of the build that refused it; failed_tree_at is the now() of
-- that write. A sync that records such a failure writes them in the statement that writes
-- last_error and last_sync_at, so failed_tree_at equals last_sync_at while that failure is the
-- source's latest: each other write of a sync moves last_sync_at away, and a failed GitHub read
-- and a successful sync write them as null.
-- The same write sets succeeded_at to '-infinity' where it is null and leaves it otherwise, so
-- after such a failure succeeded_at is not null. This release sets succeeded_at to null for each
-- source of a push as the push reaches the importer, before the delivery intake acknowledges it,
-- and the release before does so for a push that no import covered; neither touches these
-- columns. So a null succeeded_at is the mark that the next pass syncs the source, the import that
-- covers the push writes succeeded_at again, and a sync of an unchanged tree finds it remembered.
-- While a delivery intake holds its durable, the leased import pass leaves out a source whose
-- failure is current and whose succeeded_at is not null, whatever its age and whichever build
-- recorded it, since a push of the source's branch imports it. The pass of the release before
-- leaves out only a source whose succeeded_at equals last_sync_at, which '-infinity' never does,
-- so it reads such a source at each pass, as it did before.
-- Nullable columns with no default and no constraint are a catalog change that refuses and
-- rewrites no row, under architecture_sources' ACCESS EXCLUSIVE lock for milliseconds. The release
-- before neither reads nor writes them, and each of its writes of a sync or a save sets
-- last_sync_at, so a failure this release recorded stops counting once that release writes the
-- source, and the pass reads a source that release wrote as it did before.
-- An image rollback leaves these additive columns in place; no down migration is needed.
-- dispatch_reader reads the four columns, since none holds a credential.
alter table architecture_sources
    add column failed_tree_sha text,
    add column failed_tree_kind text,
    add column failed_tree_build text,
    add column failed_tree_at timestamptz;
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (failed_tree_at, failed_tree_build, failed_tree_kind, failed_tree_sha)
    on public.architecture_sources to dispatch_reader;
end
$$;
