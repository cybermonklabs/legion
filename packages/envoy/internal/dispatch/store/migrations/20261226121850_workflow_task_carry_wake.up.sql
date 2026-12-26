alter table workflow_run_launches add column review_base text;
alter table workflow_task_carried_heads
  add column joined_scopes jsonb,
  add column joined_approvals jsonb not null default '[]',
  add column joined_withdrawn boolean not null default false,
  add column landed_sha text;

create function end_joined_approval(approvals jsonb, ended timestamptz, observed_merge text default null) returns jsonb
language sql stable as $$
  select case when approvals -> -1 is not null and approvals -> -1 ->> 'ended_at' is null
    then jsonb_set(approvals, array['-1'], (approvals -> -1)
      || jsonb_build_object('ended_at', ended, 'observed_merge', observed_merge))
    else approvals end
$$;

create function joined_merge_time_upper_bound(merged timestamptz) returns timestamptz
language sql immutable strict as $$
  select merged + case when merged = date_trunc('second', merged, 'UTC')
    then interval '1 second' else interval '1 microsecond' end
$$;

create function joined_approval_holds_at(confirmed timestamptz, ended timestamptz,
  merged timestamptz, observed_before_end boolean) returns boolean
language sql immutable as $$
  select coalesce(confirmed < merged and
    (ended is null or observed_before_end is true or ended >= joined_merge_time_upper_bound(merged)), false)
$$;

create trigger check_states_owe_merged_at after update of merged_at on pull_request_heads
  for each row when (new.state = 'merged' and new.merged_at is distinct from old.merged_at)
  execute function check_states_owe_head();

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
