-- Recording or retracting a result queues settlement and verification for the check owner
-- in the same transaction. Replacing the trigger functions takes no lock on their tables.
create function verification_owe_check_result(p_issue text) returns void
language plpgsql as $$
begin
  perform check_scope_owe_issue(p_issue);
  perform verification_owe(p_issue);
end $$;
revoke all on function verification_owe_check_result(text) from public;

create or replace function check_states_owe_result() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform verification_owe_check_result(new.check_issue_key);
  return null;
end $$;

create or replace function check_states_owe_retraction() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform verification_owe_check_result(r.check_issue_key) from check_results r where r.id = new.result_id;
  return null;
end $$;
