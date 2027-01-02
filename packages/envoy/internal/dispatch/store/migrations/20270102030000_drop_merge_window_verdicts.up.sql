-- 20270102030000_drop_merge_window_verdicts.up.sql
--
-- check_run_verdicts holds the merge window's posted check runs, and triggers still copied each write to and from
-- merge_window_verdicts, which no release at or above the rollback floor names.
--
-- The migration compares the two tables first. If the old one holds a run that the new one lacks or holds otherwise, it
-- fails and changes nothing.
--
-- No .down.sql: no release at or above the rollback floor uses the table.
set local lock_timeout = '500ms';
lock table public.merge_window_verdicts, public.check_run_verdicts in access exclusive mode nowait;

do $$
declare
  compared bigint;
  missing bigint;
  differing bigint;
begin
  select count(*), count(*) filter (where kept.repo is null), count(*) filter (where kept.repo is not null
    and (was.check_run_id, was.conclusion, was.title, was.summary_sha256, was.posted_at, was.confirmed)
      is distinct from (kept.check_run_id, kept.conclusion, kept.title, kept.summary_sha256, kept.posted_at, kept.confirmed))
  into compared, missing, differing
  from public.merge_window_verdicts was
  left join public.check_run_verdicts kept
    on kept.repo = was.repo and kept.head_sha = was.head_sha and kept.check_name = 'merge-window';
  if missing + differing > 0 then
    raise exception 'merge_window_verdicts has % rows: check_run_verdicts lacks % and differs in %',
      compared, missing, differing;
  end if;
  if compared > 0 then
    raise warning 'compared % rows of merge_window_verdicts with check_run_verdicts: % missing, % differing',
      compared, missing, differing;
  end if;
end
$$;

drop trigger check_run_verdicts_journal_lock on public.check_run_verdicts;
drop trigger check_run_verdicts_mirror on public.check_run_verdicts;
-- legion-envoy-vX.Y.Z stopped using merge_window_verdicts.
-- squawk-ignore ban-drop-table
drop table public.merge_window_verdicts;
-- squawk-ignore ban-drop-function
drop function public.merge_window_verdicts_mirror();
-- squawk-ignore ban-drop-function
drop function public.check_run_verdicts_mirror();
