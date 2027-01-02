-- 20270102030001_drop_merge_window_post_attempts.up.sql
--
-- check_run_post_attempts holds the merge window's attempts to post a check run, and triggers still copied each write to
-- and from merge_window_post_attempts, which no release at or above the rollback floor names.
--
-- The migration compares the two tables first. If the old one holds an attempt that the new one lacks or holds otherwise, it
-- fails and changes nothing. A copied attempt has "mirrored:" before its installation, in whichever table the copy stands.
--
-- The triggers go before the update that takes "mirrored:" off, which would fire them. The journal's lock goes with the last
-- table that takes it, so 20270102030000 comes first.
--
-- No .down.sql: no release at or above the rollback floor uses the table.
set local lock_timeout = '500ms';
lock table public.merge_window_post_attempts, public.check_run_post_attempts in access exclusive mode nowait;

do $$
declare
  compared bigint;
  missing bigint;
  differing bigint;
begin
  select count(*), count(*) filter (where kept.id is null), count(*) filter (where kept.id is not null
    and (regexp_replace(was.installation, '^mirrored:', ''), was.attempted_at, was.repo, was.head_sha, was.unresolved,
        was.creates_run, was.received_run_id, was.observe_after, was.success_held_until)
      is distinct from (regexp_replace(kept.installation, '^mirrored:', ''), kept.attempted_at, kept.repo, kept.head_sha,
        kept.unresolved, kept.creates_run, kept.received_run_id, kept.observe_after, kept.success_held_until))
  into compared, missing, differing
  from public.merge_window_post_attempts was
  left join public.check_run_post_attempts kept on kept.id = was.id and kept.check_name = 'merge-window';
  if missing + differing > 0 then
    raise exception 'merge_window_post_attempts has % rows: check_run_post_attempts lacks % and differs in %',
      compared, missing, differing;
  end if;
  if compared > 0 then
    raise warning 'compared % rows of merge_window_post_attempts with check_run_post_attempts: % missing, % differing',
      compared, missing, differing;
  end if;
end
$$;

drop trigger check_run_post_attempts_journal_lock on public.check_run_post_attempts;
drop trigger check_run_post_attempts_mirror on public.check_run_post_attempts;
update public.check_run_post_attempts set installation = regexp_replace(installation, '^mirrored:', '')
where installation like 'mirrored:%';
-- legion-envoy-vX.Y.Z stopped using merge_window_post_attempts.
-- squawk-ignore ban-drop-table
drop table public.merge_window_post_attempts;
-- squawk-ignore ban-drop-function
drop function public.merge_window_post_attempts_number();
-- squawk-ignore ban-drop-function
drop function public.merge_window_post_attempts_mirror();
-- squawk-ignore ban-drop-function
drop function public.check_run_post_attempts_mirror();
-- squawk-ignore ban-drop-function
drop function public.check_run_journal_lock();
