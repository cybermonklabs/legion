-- owner: platform
-- A build at owner-lock protocol 0 publishes no dashboard.
alter table public.dashboard_builds
  add constraint dashboard_builds_owner_lock_protocol_set check (owner_lock_protocol <> 0) not valid;
