-- 20261227063658_check_states_attribution_repair.down.sql
create or replace function check_states_owe(p_issue text) returns void language plpgsql as $$
begin
  if p_issue is null then
    return;
  end if;
  insert into check_states_owed (issue_key) values (p_issue);
  perform pg_notify('dispatch_check_states_owed', '');
end $$;

drop table check_states_attribution_owed;

delete from schema_migrations where version = 20261227063658;
