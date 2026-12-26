alter table workflow_run_launches add column review_base text;
alter table workflow_task_carried_heads
  add column joined_scopes jsonb,
  add column joined_withdrawn boolean not null default false,
  add column landed_sha text;

create function check_states_owe_merge_basis() returns trigger language plpgsql as $$
declare
  prior_branch text;
begin
  if tg_op = 'UPDATE' then
    if new.base_sha = old.base_sha and new.default_branch = old.default_branch then
      return null;
    end if;
    prior_branch := old.default_branch;
  end if;
  perform check_states_owe(owed.issue_key)
  from (
    select distinct h.issue_key
    from pull_request_heads h
    where lower(h.repo) = new.repo and h.state = 'open' and h.attribution_complete
      and h.base_ref in (new.default_branch, prior_branch)
      and exists (select from workflow_task_attempt_inputs i where i.issue_key = h.issue_key and not i.attests)
  ) owed;
  return null;
end $$;

create trigger check_states_owe_merge_basis
  after insert or update of default_branch, base_sha on merge_window_repositories
  for each row execute function check_states_owe_merge_basis();
