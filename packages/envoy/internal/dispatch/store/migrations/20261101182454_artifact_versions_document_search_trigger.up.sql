-- 20261101182454_artifact_versions_document_search_trigger.up.sql
-- replaces: 20261101182454_artifact_versions_document_search_trigger.up.sql sha256:834613b9af6276ef128b73659e9ed282ffeb57f6cdfcc52e5e085f2174f73793
-- replaces: 20261101182454_artifact_versions_document_search_trigger.up.sql sha256:2457a177c3e7f00adcac1f3c44270bab3cdec01f09d53ea675e8abe63b8a37f6
-- replaces: 20261101182454_artifact_versions_document_search_trigger.up.sql sha256:baa637a72e13f4138d0bc740a18c07713eba2480e269048350ff8dd6ebba8c0f
-- replaces: 20261101182454_artifact_versions_document_search_trigger.up.sql sha256:8bd4f0304975105fcd56185c51141414fde72491b5548521873d16db19f0fee8
-- Keeps 20261101182447's document_search in step with artifact_versions: every version with
-- markdown that any build writes replaces its document's row, unless the row already names a
-- higher version.
--
-- A function and a trigger alone: neither statement reads a row. Keeping the trigger in its own
-- migration (0122's precedent) holds artifact_versions' lock alone for catalog work rather
-- than for the separate reindex of stored rows. The table measured 5.2 GiB when written.
--
-- It fires AFTER, so 0058's BEFORE trigger has filled new.search by the time it reads it.
-- `update of search` is in the column list deliberately: a writer that sets
-- artifact_versions.search directly (api/related_recall_test.go empties and refills it) would
-- otherwise leave this table holding what the markdown says, behind what the version holds.
--
-- `when (new.markdown is not null)` for the reason 0122's trigger carries the same guard: a
-- column list restricts an update but never an insert, so a version with no markdown - an image
-- or a file upload - fires this trigger too, and its search is null, every function of 0058's
-- expression being strict. Without the guard, the trigger's insert would put that null into
-- document_search.search, which 20261101182447 declares not null, so the version's write would
-- fail. The guard lets the write go through and leaves the document's last version with text
-- standing, which is the row search reads.
--
-- `where excluded.number >= document_search.number` is what keeps the latest version's vector:
-- a version whose transaction opened before a higher-numbered one and committed after it, and an
-- edit of an old version's markdown, both leave the higher number in place. `>=` rather than `>`
-- so that a rewrite of the version the row already names still updates it.
--
-- No filter on the artifact's kind: that would read artifacts inside the trigger on every
-- version write, and a row for an artifact that is not a doc is harmless, since every reader of
-- document_search joins artifacts on a.kind = 'doc'.
--
-- `artifact_versions_document_search` is both the function and the `after insert or update of
-- markdown, search` trigger on `artifact_versions`. A trigger runs only on
-- later writes and rewrites no stored row.
--
-- The risk is its lock. `create trigger` takes `SHARE ROW EXCLUSIVE` on `artifact_versions`, the
-- table every document save writes and every search page reads for its snippet. It does not
-- conflict with `ACCESS SHARE` reads, but waits for in-flight version writes and holds other
-- version writes until commit.
--
-- `internal/pgmigrate` bounds the runner's first lock with `pgmigrate.FirstLockTimeout` and the
-- trigger statement's wait with `pgmigrate.LockTimeout`. Lock timeouts retry within the run's
-- shared budget, with capped doubling pauses and no migration lock held between attempts
-- (`internal/pgmigrate/doc.go`). A blocker that outlasts that budget fails the migration run. At a
-- boot with DISPATCH_MIGRATE_STEP off, old pods keep serving during a roll, while the new pod
-- never serves and restarts; with the step on, `envoy-dispatch migrate` fails. The failed
-- transaction left no version record, so the next boot with the step off, or the next
-- `envoy-dispatch migrate` with it on, can apply the migration from the same state.
create or replace function artifact_versions_document_search() returns trigger language plpgsql as $$
begin
  insert into document_search (artifact_id, number, created_at, search)
  values (new.artifact_id, new.number, new.created_at, new.search)
  on conflict (artifact_id) do update
     set number = excluded.number, created_at = excluded.created_at, search = excluded.search
   where excluded.number >= document_search.number;
  return null;
end;
$$;
create trigger artifact_versions_document_search after insert or update of markdown, search on artifact_versions
  for each row when (new.markdown is not null) execute function artifact_versions_document_search();
