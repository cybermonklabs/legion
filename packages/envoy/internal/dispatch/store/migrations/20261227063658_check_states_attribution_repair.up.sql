-- 20261227063658_check_states_attribution_repair.up.sql
--
-- check_states_attribution_owed records work under the whole-history attribution semantics.
-- Older settlers delete only check_states_owed, so their acknowledgement cannot consume these
-- marks. Each mark has its own identity and no foreign key; a writer takes no issue-row lock.
-- A settler captures the identities before computation and deletes only those identities in the
-- transaction that publishes its answer. Later marks stay owed. Every ordinary owing operation
-- also owes these semantics, including current, former and linked head scopes selected by its
-- existing caller. Existing publications are marked once, including already-incomplete credits.
-- The transaction creates and writes this new relation alone; its reads of check_state_serials
-- take ACCESS SHARE. The down file restores ordinary owing and removes the repair relation.
create table check_states_attribution_owed (
  id bigint generated always as identity primary key,
  issue_key text not null
);

create index check_states_attribution_owed_issue on check_states_attribution_owed (issue_key, id);

create or replace function check_states_owe(p_issue text) returns void language plpgsql as $$
begin
  if p_issue is null then
    return;
  end if;
  insert into check_states_owed (issue_key) values (p_issue);
  insert into check_states_attribution_owed (issue_key) values (p_issue);
  perform pg_notify('dispatch_check_states_owed', '');
end $$;

insert into check_states_attribution_owed (issue_key)
select issue_key from check_state_serials;

select pg_notify('dispatch_check_states_owed', '');
