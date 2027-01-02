create or replace function check_states_owe_result() returns trigger language plpgsql as $$
begin
  perform check_states_owe(new.check_issue_key);
  return null;
end $$;

create or replace function check_states_owe_retraction() returns trigger language plpgsql as $$
begin
  perform check_states_owe(r.check_issue_key) from check_results r where r.id = new.result_id;
  return null;
end $$;

drop function verification_owe_check_result(text);
