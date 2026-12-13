-- 20261213085137_doc_updates_held_back.up.sql
--
-- Whether a stored row holds a page's held-back part, so that a catch-up reads the guarded
-- markers (doc_guarded_ranges, migration 20261209061329) only for a row that may hold one.
--
--   doc_updates.held_back
--                      true where the append that stored the row held a page's part back
--                      (docs.PgVersioned.AppendGuardedUpdate), false where this release stored
--                      the row with none: every other append, and a rebuild's seed, whose
--                      transaction deletes the document's markers. Null is unknown: a row the
--                      release before this one stores, since its inserts name their columns and
--                      this is not one of them, and a row whose bytes were rewritten after the
--                      mark was written. A compaction of this release writes on its fold point
--                      what the rows it folded say together: null where one of them is null,
--                      else true where one of them is true, else false (docs.writeCompaction).
--                      A catch-up reads the markers when one row it reads is not false
--                      (docs.readCatchUp).
--
--   doc_updates_rewritten
--                      clears the mark of every row whose update column an update sets. A
--                      compaction of the release before this one folds rows, held-back parts
--                      among them, into its fold point's row with an update that sets update and
--                      content_changed alone, and a marker then names that row: the row's mark
--                      from before no longer says what its bytes hold. A compaction of this
--                      release writes the mark in a statement of its own after the rewrite, and
--                      the rewrites of a landing and of a refusal leave the row unknown.
--
-- The column has no default, so adding it rewrites no row, and every row stored before this
-- release is unknown. The release before this one neither reads nor writes it, and serves beside
-- this one while the release rolls. Neither holds a credential.
--
-- The way back is an image rollback alone: the trigger keeps every row the release before
-- rewrites unknown, so rolling forward again trusts no mark its compaction left stale. By hand,
-- with no process of this release serving, the block below also takes the schema back, and the
-- last statement makes the next boot of this release apply this migration again.
--
-- drop trigger doc_updates_rewritten on doc_updates;
-- drop function doc_updates_rewritten();
-- alter table doc_updates drop column held_back;
-- delete from schema_migrations where version = 20261213085137;
alter table doc_updates add column held_back boolean;

create function doc_updates_rewritten() returns trigger language plpgsql as $$
begin
    new.held_back := null;
    return new;
end;
$$;

create trigger doc_updates_rewritten
    before update of update on doc_updates
    for each row execute function doc_updates_rewritten();
