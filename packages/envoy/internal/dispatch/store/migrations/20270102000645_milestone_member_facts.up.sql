set local lock_timeout = '500ms';
alter table public.workflow_tuples add constraint workflow_milestone_member_fact_shape check (
  case when from_kind = 'milestone' and kind in ('issues', 'waits_for', 'hours_left') then
    to_kind = 'value' and case kind
      when 'issues' then jsonb_typeof(to_id::jsonb) = 'array'
      when 'waits_for' then coalesce(
        jsonb_typeof(to_id::jsonb->'milestones') = 'array' and jsonb_typeof(to_id::jsonb->'issues') = 'array', false)
      when 'hours_left' then jsonb_typeof(to_id::jsonb) = 'null' or coalesce(
        jsonb_typeof(to_id::jsonb->'from') = 'number' and jsonb_typeof(to_id::jsonb->'to') = 'number', false)
    end
  else true end
) not valid;
