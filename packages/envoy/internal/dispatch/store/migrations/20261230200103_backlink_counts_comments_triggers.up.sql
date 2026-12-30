-- 20261230200103_backlink_counts_comments_triggers.up.sql
--
-- The marking triggers of comments, a relation the ask's kept inbound count reads from this
-- release on (20261221015400_backlink_counts gives the design; 20261221015401 to 20261221015412
-- make the other relations' triggers).
--
-- The count leaves out every edge whose source is a comment of no issue and no document, or one of
-- its blocks (refs' directPost), so it reads each source comment's issue_key and artifact_id. Such
-- a comment's row changes the count where it is inserted or deleted, or where its issue and
-- document come or go: for each, backlink_mark_comments records a backlink_pending row of kind
-- comment keyed by the comment's id, and the worker, after the commit, marks each ask the comment's
-- links and its blocks' links reach (refs' keptPendingReach), as it does for every kind whose asks
-- a lookup inside the writer's transaction could miss. A comment of an issue or a document records
-- nothing, since the count reads its edges as before; each trigger's WHEN tests that before the
-- function runs.
--
-- No test of the mirroring guard (dispatch.mirroring): the guard keeps a trigger from owing a
-- record the bridge copies from the message, and it copies no mark here, since messages is no
-- relation the count reads. So the comment the bridge makes of a direct message records its row as
-- a write of it does: one pending row for each comment of no issue and no document.
--
-- The release before this one reads no comment in its count, and its worker takes a pending row of
-- a kind its expansion has no rule for as reaching no ask and deletes it (refs' expand and
-- keptPendingReach at 31d2a5f8), so it serves on this schema unchanged.
--
-- Each statement is a `create function`, a `create trigger` or an `alter table ... enable always
-- trigger`, each locking comments alone and reading no row; a `create trigger` or an `enable always
-- trigger` takes SHARE ROW EXCLUSIVE, which waits for writers only. Half a second, shorter than
-- deadlock_timeout, bounds the wait as every migration of this release does
-- (pgmigrate.RetryLockTimeouts). The triggers fire in every session, session_replication_role =
-- replica included (ENABLE ALWAYS), as the other relations' do. The rollback is its .down.sql.
set local lock_timeout = '500ms';

create function public.backlink_mark_comments() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  keys text[] := array[]::text[];
begin
  if tg_op <> 'INSERT' then
    keys := keys || old.id::text;
  end if;
  if tg_op <> 'DELETE' then
    keys := keys || new.id::text;
  end if;
  perform public.backlink_mark_pending('comment', keys);
  return null;
end $$;
revoke execute on function public.backlink_mark_comments() from public;

create trigger backlink_mark_comments_insert after insert on public.comments
  for each row when (new.issue_key is null and new.artifact_id is null)
  execute function public.backlink_mark_comments();
create trigger backlink_mark_comments_update after update on public.comments
  for each row when ((old.issue_key is null and old.artifact_id is null) is distinct from (new.issue_key is null and new.artifact_id is null)
    or (old.id is distinct from new.id and ((old.issue_key is null and old.artifact_id is null) or (new.issue_key is null and new.artifact_id is null))))
  execute function public.backlink_mark_comments();
create trigger backlink_mark_comments_delete after delete on public.comments
  for each row when (old.issue_key is null and old.artifact_id is null)
  execute function public.backlink_mark_comments();
create trigger backlink_mark_comments_truncate before truncate on public.comments
  for each statement execute function public.backlink_mark_truncate();
alter table public.comments enable always trigger backlink_mark_comments_insert;
alter table public.comments enable always trigger backlink_mark_comments_update;
alter table public.comments enable always trigger backlink_mark_comments_delete;
alter table public.comments enable always trigger backlink_mark_comments_truncate;
