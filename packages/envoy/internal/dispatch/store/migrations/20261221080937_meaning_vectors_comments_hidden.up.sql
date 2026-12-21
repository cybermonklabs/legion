-- Creates the hiding triggers of one owner table (migration 20261221080934 says why each table has
-- a migration of its own): SHARE ROW EXCLUSIVE on that table alone, lost to a deadlock race
-- before deadlock_timeout by the lock_timeout below, as 0066's is, and tried again by the runner.
set local lock_timeout = '500ms';

create constraint trigger meaning_vectors_comment_hidden after update of deleted_at on public.comments
deferrable initially deferred for each row when (old.deleted_at is null and new.deleted_at is not null)
execute function public.meaning_vectors_owner_hidden();
create constraint trigger meaning_vectors_comment_hidden_delete after delete on public.comments
deferrable initially deferred for each row when (old.deleted_at is null) execute function public.meaning_vectors_owner_hidden();
