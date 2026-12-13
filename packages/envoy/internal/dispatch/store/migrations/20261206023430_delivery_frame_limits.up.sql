-- Each API delivery try reads this pair in its existing claim statement, not in a separate
-- frame read. The request's viewer is not the frame's reader: both probes must see every project
-- and person, so this function runs as its owner with search_path pinned. It answers only whether
-- any project is private and whether a private project or a limited member can require masking.
-- The read login may already read both columns, so this read-only function needs no PUBLIC grant
-- exception. STABLE makes its statements read-only and uses the claim statement's snapshot.
--
-- A failure to read the pair is returned explicitly, not mistaken for two false facts. The claim
-- still commits, and its sender logs the failure, sends nothing and takes frameUnreadFailure's
-- existing retry, reading a fresh pair in the next try's claim. No failed pair reaches a frame.
-- An error of the claim itself still fails that claim as before.
--
-- CREATE FUNCTION writes the catalog alone: no row is read, rewritten or refused by this
-- migration, and no table is locked. It is expand-only, needs no down migration, and sorts before
-- 20261211150005_dispatch_app_role. The catalog check holds its grants.

create function public.dispatch_delivery_frame_limits()
returns table (any_private boolean, hides boolean, failure text)
language plpgsql stable parallel unsafe rows 1 security definer
set search_path = pg_catalog, public
as $$
begin
  return query
    select private_project.found,
           private_project.found or exists (select 1 from public.people where member_kind = 'restricted'),
           ''::text
    from (select exists (select 1 from public.projects where visibility = 'private') as found) private_project;
exception when query_canceled or others then
  return query select false, false, sqlstate || ': ' || sqlerrm;
end
$$;
