-- replaces: 20261212000635_graph_supertags_plan_task_size_creatable_19.up.sql sha256:bbefe58672739b4af71f220954a64f12a569068c81b99b2864420754f87530d5
-- replaces: 20261212000635_graph_supertags_plan_task_size_creatable_19.up.sql sha256:faadb597cebb0c2ec029198d52c3f6121bd523fdcebf352a58443abc9fb4e503
update graph_nodes
set attributes = '{"kind": "minutes", "since": 16, "creatable_since": 19, "name": "size", "store_name": "size", "position": 6}'::jsonb
where kind = 'attribute' and id = 'plan_task/size';

-- Keep the earlier tuple in history and append the node's new value.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'plan_task/size', 'creatable_since', 'value', '19', now(), '{"kind": "system", "id": "block-schema-plan-task-size-creatable-19"}'::jsonb, 0, null, true);
