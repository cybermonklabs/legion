alter table workflow_task_carried_heads
  add column if not exists joined_approvals jsonb not null default '[]';

create or replace function end_joined_approval(approvals jsonb, ended timestamptz, observed_merge text default null) returns jsonb
language sql stable as $$
  select case when approvals -> -1 is not null and approvals -> -1 ->> 'ended_at' is null
    then jsonb_set(approvals, array['-1'], (approvals -> -1)
      || jsonb_build_object('ended_at', ended, 'observed_merge', observed_merge))
    else approvals end
$$;

create or replace function joined_merge_time_upper_bound(merged timestamptz) returns timestamptz
language sql immutable strict as $$
  select merged + case when merged = date_trunc('second', merged, 'UTC')
    then interval '1 second' else interval '1 microsecond' end
$$;

create or replace function joined_approval_holds_at(confirmed timestamptz, ended timestamptz,
  merged timestamptz, observed_before_end boolean) returns boolean
language sql immutable as $$
  select coalesce(confirmed < merged and
    (ended is null or observed_before_end is true or ended >= joined_merge_time_upper_bound(merged)), false)
$$;

create or replace trigger check_states_owe_merged_at after update of merged_at on pull_request_heads
  for each row when (new.state = 'merged' and new.merged_at is distinct from old.merged_at)
  execute function check_states_owe_head();
