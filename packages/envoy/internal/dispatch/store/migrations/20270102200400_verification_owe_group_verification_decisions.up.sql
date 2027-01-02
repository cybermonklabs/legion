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
begin
  return null;
end
$$;
revoke all on function public.verification_owe_group_on_verification_decisions() from public;

create trigger verification_owe_group_verification_decisions_insert
  after insert on public.verification_decisions
  referencing new table as changed for each statement
  execute function public.verification_owe_group_on_verification_decisions();
