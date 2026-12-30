-- A check-state decision whose GitHub tip differs from its recorded base waits for the window's next base observation.
create table check_state_base_waits (
    issue_key text not null references issues (key) on delete cascade,
    repo text not null,
    check_after timestamptz not null default (statement_timestamp() + interval '10 minutes'),
    primary key (issue_key, repo)
);

create index check_state_base_waits_by_repo on check_state_base_waits (repo);
grant select (issue_key, repo, check_after) on check_state_base_waits to dispatch_reader;

create or replace function check_states_owe_merge_basis() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  owed_issue text;
  prior_branch text;
begin
  if tg_op = 'UPDATE' then
    prior_branch := old.default_branch;
    if new.base_sha = old.base_sha and new.default_branch = old.default_branch then
      return null;
    end if;
  end if;
  for owed_issue in
    with released as (
      delete from check_state_base_waits
      where repo = new.repo
      returning issue_key
    )
    select issue_key from released
    union
    select h.issue_key
    from pull_request_heads h
    where lower(h.repo) = new.repo and h.state = 'open' and h.attribution_complete
      and h.base_ref in (new.default_branch, prior_branch)
      and exists (select from workflow_task_attempt_inputs i where i.issue_key = h.issue_key and not i.attests)
  loop
    perform check_states_owe(owed_issue);
  end loop;
  return null;
end $$;

revoke execute on function check_states_owe_merge_basis() from public;
