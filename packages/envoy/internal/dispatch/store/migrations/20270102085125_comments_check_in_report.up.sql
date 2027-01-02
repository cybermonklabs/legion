-- The check-in report that a comment holds: the check-in it answers and the due time it counts for,
-- both or neither. A report is a comment of the check-in's thread that the check-in's session wrote,
-- and its body is the text of the report's fields. No release before this one names the columns.
--
--   check_in_id       the check-in, check_ins.id. Its foreign key comes in 20270102085126.
--   check_in_due_at   the due time the report counts for. One comment that is not deleted holds the
--                     report of each check-in and due time (20270102085127).
--
-- Each column is nullable with no default and rewrites no row. The check is added `not valid`, so
-- it reads no stored row, and every stored row has neither column. The statements take ACCESS
-- EXCLUSIVE on comments, and on no other table, until commit, and every read and write of comments
-- waits behind them. Half a second, shorter than deadlock_timeout, makes this migration give up
-- first with 55P03, having applied nothing, and the runner tries it again within its retry budget
-- (pgmigrate.RetryLockTimeouts).
set local lock_timeout = '500ms';

alter table public.comments
  add column check_in_id uuid,
  add column check_in_due_at timestamptz,
  add constraint comments_check_in_report_both
    check ((check_in_id is null) = (check_in_due_at is null)) not valid;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (check_in_id, check_in_due_at) on public.comments to dispatch_reader;
  end if;
end
$$;
