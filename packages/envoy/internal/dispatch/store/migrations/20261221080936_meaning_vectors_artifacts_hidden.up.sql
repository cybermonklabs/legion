-- Creates the hiding triggers of one owner table (migration 20261221080934 says why each table has
-- a migration of its own): SHARE ROW EXCLUSIVE on that table alone, lost to a deadlock race
-- before deadlock_timeout by the lock_timeout below, as 0066's is, and tried again by the runner.
set local lock_timeout = '500ms';

create constraint trigger meaning_vectors_artifact_hidden_delete after delete on public.artifacts
deferrable initially deferred for each row execute function public.meaning_vectors_owner_hidden();
