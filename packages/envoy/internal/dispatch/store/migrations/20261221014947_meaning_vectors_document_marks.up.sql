-- Creates the hiding triggers of one owner table (migration 20261221014941 says why each table has
-- a migration of its own): SHARE ROW EXCLUSIVE on that table alone, lost to a deadlock race
-- before deadlock_timeout by the lock_timeout below, as 0066's is, and tried again by the runner.
set local lock_timeout = '500ms';

create constraint trigger meaning_vectors_document_marked after insert or update of deleted_at, artifact_id on public.artifact_deletions
deferrable initially deferred for each row when (new.deleted_at is not null)
execute function public.meaning_vectors_document_marked();
create trigger meaning_vectors_document_unmarked after update of deleted_at, artifact_id or delete on public.artifact_deletions
for each row when (old.deleted_at is not null) execute function public.meaning_vectors_document_unmarked();
