-- 20261201174912_artifact_object_removals.up.sql
--
-- The objects of the files bucket (DISPATCH_FILE_STORE_BUCKET, files.Store) owed a removal: the
-- hash of each version a delete of a file cleared (20261201174845_artifact_versions_deleted), so
-- that the removal pass deletes the hash's object once no live version holds the hash.
--
--   sha256      the object's key in the store (files.Key), the hash the deleted version held: 64
--               lower-case hex digits, as artifact_versions.sha256 holds it.
--   owed_at     when the removal was last owed. A delete that clears the hash of a row already
--               here owes it again: `insert ... on conflict (sha256) do update set owed_at =
--               now(), removed_at = null`.
--   removed_at  when the pass deleted the object, null while the removal is owed. The pass keeps
--               a removed row for 24 hours, so an upload that wrote the object before the removal
--               and commits after it finds the row, puts the object again and deletes the row.
--   tried_at    when the pass last tried a removal that failed, and last_error that failure's
--               error. The row stays owed and a later pass tries it again.
--
-- No foreign key: one object serves every version that holds its hash, of any file, and the row
-- is the removal's, which outlives each of them. A key to artifact_versions would also make the
-- census size that table, 5.2 GiB, against its 1 GiB limit (cmd/dispatch/README.md, "Pre-deploy
-- census").
--
-- Each insert of a row, and each update of its owed_at or removed_at that leaves it owed
-- (removed_at null), announces itself on dispatch_object_removals_owed at commit
-- (files.RemovalsOwedChannel), which wakes the removal pass in every process through its shared
-- listener, so a removal runs after the commit of the delete that owes it rather than at the
-- pass's timer. A trigger rather than a notify in Go, as 0157's on document_edit_notices, so every
-- statement that owes a removal wakes the pass, whichever writer sends it. The pass's mark of a
-- removal sets removed_at and leaves the row removed, and its record of a failed try names
-- tried_at and last_error alone, so neither announces anything and a failed try wakes no pass. A
-- delete of a row is never seen. Postgres folds the repeats of one transaction into one
-- notification.
--
-- A new table, its function and its trigger, which name no other: the transaction locks only
-- them, which no other session can reach before the commit, and nothing existing is read, locked
-- or rewritten. The release before this migration neither reads nor writes the table, so it rolls
-- beside this one (cmd/dispatch/README.md, "Database migrations"). The census answers 0.
create table artifact_object_removals (
    sha256 text primary key check (sha256 ~ '^[0-9a-f]{64}$'),
    owed_at timestamptz not null default now(),
    removed_at timestamptz,
    tried_at timestamptz,
    last_error text
);

create function artifact_object_removals_owed_notify() returns trigger language plpgsql as $$
begin
  perform pg_notify('dispatch_object_removals_owed', '');
  return null;
end $$;
create trigger artifact_object_removals_owed_notify after insert or update of owed_at, removed_at on artifact_object_removals
  for each row when (new.removed_at is null)
  execute function artifact_object_removals_owed_notify();
