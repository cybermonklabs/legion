-- 20270102053622_milestone_status_fact.up.sql checks explicit milestone status facts.
set local lock_timeout = '500ms';
alter table public.workflow_tuples add constraint workflow_milestone_status_fact_shape check (
  case when from_kind = 'milestone' and kind = 'status' then
    to_kind = 'value' and case jsonb_typeof(to_id::jsonb)
      when 'null' then true
      when 'object' then coalesce(
        to_id::jsonb - 'status' - 'note' = '{}'::jsonb
        and case to_id::jsonb->>'status'
          when 'blocked' then jsonb_typeof(to_id::jsonb->'note') = 'string'
            and char_length(to_id::jsonb->>'note') between 1 and 200
            and to_id::jsonb->>'note' ~ '[^[:space:]]'
          when 'not_started' then jsonb_typeof(to_id::jsonb->'note') = 'null'
          when 'under_way' then jsonb_typeof(to_id::jsonb->'note') = 'null'
          else false
        end, false)
      else false
    end
  else true end
) not valid;
