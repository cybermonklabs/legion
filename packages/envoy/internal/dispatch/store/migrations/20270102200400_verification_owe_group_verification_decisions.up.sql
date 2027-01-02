-- 20270102200400_verification_owe_group_verification_decisions.up.sql: a member's new decision at the
-- head its merge group merges marks the group owed.
--
-- The verification writer stores each changed decision of a pull request at a head in
-- verification_decisions. Where a stored decision is of a pull request at the head that a live
-- merge group is bound to for it (verification_group_members), the group is marked owed in the same
-- statement, so the writer decides the group again with the new decision. A decision at any other
-- commit marks nothing.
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
        on lower(b.repo) = lower(d.repo) and b.number = d.number and b.member_head = d.head_sha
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
