-- 20270102200400_verification_owe_group_verification_decisions.up.sql: a new decision at the head
-- a merge group merges a member at marks the group owed.
--
-- The verification writer stores each changed decision of a pull request at a head in
-- verification_decisions, for each pull request that decides the run there. A member passes only
-- where every pull request that decides at its queued head passes, the member or another. So where
-- a stored decision is at the head that a live merge group is bound to for a member
-- (verification_group_members), whichever pull request it is of, the group is marked owed in the
-- same statement, and the writer decides the group again with the new decision. A decision at any
-- other commit marks nothing.
--
-- Locks: create trigger takes SHARE ROW EXCLUSIVE on verification_decisions alone.
-- The way back is an image rollback and this file's rollback.
set local lock_timeout = '3s';

create function public.verification_owe_group_on_verification_decisions() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  grouped record;
begin
  for grouped in
    select b.repo, array_agg(distinct b.head_sha) as heads
      from changed d
      join public.verification_group_members b
        on lower(b.repo) = lower(d.repo) and b.member_head = d.head_sha
      join public.merge_window_merge_groups g on g.repo = b.repo and g.head_sha = b.head_sha and g.destroyed_at is null
     group by b.repo
  loop
    perform public.verification_owe_group(grouped.repo, grouped.heads);
  end loop;
  return null;
end
$$;
revoke all on function public.verification_owe_group_on_verification_decisions() from public;

create trigger verification_owe_group_verification_decisions_insert
  after insert on public.verification_decisions
  referencing new table as changed for each statement
  execute function public.verification_owe_group_on_verification_decisions();
