set local lock_timeout = '500ms';
alter table public.workflow_tuples add constraint workflow_milestone_member_fact_shape check (
  case when from_kind = 'milestone' and kind in ('issues', 'waits_for', 'expected_at', 'expected_first_at') then
    to_kind = 'value' and case kind
      when 'issues' then jsonb_typeof(to_id::jsonb) = 'array'
      when 'waits_for' then coalesce(
        jsonb_typeof(to_id::jsonb->'milestones') = 'array' and jsonb_typeof(to_id::jsonb->'issues') = 'array', false)
      else jsonb_typeof(to_id::jsonb) in ('string', 'null')
    end
  else true end
) not valid;
