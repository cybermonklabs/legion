-- A change in attribution completeness wakes verification even when the owner stays the same.
-- The trigger takes SHARE ROW EXCLUSIVE on pull_request_heads alone.
set local lock_timeout = '3s';

create function verification_owe_on_pull_request_attribution() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform verification_owe_pull_request(new.repo, new.number);
  return null;
end $$;
revoke all on function verification_owe_on_pull_request_attribution() from public;

create trigger verification_owe_pull_request_attribution_update after update on pull_request_heads
  for each row when (old.attribution_complete is distinct from new.attribution_complete)
  execute function verification_owe_on_pull_request_attribution();
