-- 20270102070050_milestone_facts_of_graph_tuples.up.sql — graph_tuples refuses a fact of a milestone that has the wrong shape.
--
-- They are the rules that 20270102040523_milestone_member_facts and 20270102053622_milestone_status_fact
-- give workflow_tuples. That table becomes a view, which holds no rule of its own, and each fact is then a
-- row of graph_tuples alone.
--
-- The rules read no stored row, but they wait for the open reads and writes of graph_tuples, and later ones
-- wait behind them. So a try gives up after half a second, and the runner tries again. One statement adds
-- both, so graph_tuples is locked once.
set local lock_timeout = '500ms';
alter table public.graph_tuples add constraint workflow_milestone_member_fact_shape check (
  case when from_kind = 'milestone' and kind in ('issues', 'waits_for', 'expected_at', 'expected_first_at') then
    to_kind = 'value' and case kind
      when 'issues' then jsonb_typeof(to_id::jsonb) = 'array'
      when 'waits_for' then coalesce(
        jsonb_typeof(to_id::jsonb->'milestones') = 'array' and jsonb_typeof(to_id::jsonb->'issues') = 'array'
        and (not (to_id::jsonb ? 'asks') or jsonb_typeof(to_id::jsonb->'asks') = 'array'), false)
      else case jsonb_typeof(to_id::jsonb)
        when 'null' then true
        when 'string' then
          (to_id::jsonb #>> '{}') ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}T([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9]([.][0-9]{1,9})?Z$'
          and pg_input_is_valid(regexp_replace(left(to_id::jsonb #>> '{}', 10), '^0000-', '2000-'), 'date')
        else false
      end
    end
  else true end
) not valid, add constraint workflow_milestone_status_fact_shape check (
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
