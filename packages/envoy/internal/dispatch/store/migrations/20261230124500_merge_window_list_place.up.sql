-- 20261230124500_merge_window_list_place.up.sql: how far the merge window's reconcile has read a
-- repository's list of open pull requests.
--
-- Where a repository has more open pull requests than one pass can list, a complete read is a round
-- of several passes, and each of them goes on from the place that the pass before it stored:
-- list_cursor, GitHub's cursor behind the last page that was read; list_after, the highest number
-- that the round has read; list_started_at, when the round began; and list_base_sha, the default
-- branch's commit that its newest pass read. list_base_moved_at is when a pass of the round last
-- found another commit than the pass before it.
--
-- A place counts only while list_started_at is later than the repository's complete_read_at: the
-- release before leaves these columns as they are when it reads the list whole. It neither reads nor
-- writes them, so every row that it writes meets the check.
--
-- Locks: ACCESS EXCLUSIVE on merge_window_reconcile_attempts, which has one row for each configured
-- repository, for this short transaction. Nullable columns with no default rewrite no row.
alter table public.merge_window_reconcile_attempts
  add column list_cursor text,
  add column list_after bigint,
  add column list_started_at timestamptz,
  add column list_base_sha text,
  add column list_base_moved_at timestamptz,
  add constraint merge_window_reconcile_attempts_list_place
    check (num_nulls(list_cursor, list_after, list_started_at, list_base_sha) in (0, 4)
      and (list_base_moved_at is null or list_started_at is not null)) not valid;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (list_cursor, list_after, list_started_at, list_base_sha, list_base_moved_at)
      on public.merge_window_reconcile_attempts to dispatch_reader;
  end if;
end
$$;
