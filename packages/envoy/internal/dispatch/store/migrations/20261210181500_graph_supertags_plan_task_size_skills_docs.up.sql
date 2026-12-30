-- replaces: 20261210181500_graph_supertags_plan_task_size_skills_docs.up.sql sha256:3e7e7c2151e244b64be95c58f3f2f98280efb4dfd82b3c020df516f26fc1d7fd
-- replaces: 20261210181500_graph_supertags_plan_task_size_skills_docs.up.sql sha256:616b669746f2a7397ec1c011378686590a67c381c1b02ef7cad1f7df6afeb93a
-- replaces: 20261210181500_graph_supertags_plan_task_size_skills_docs.up.sql sha256:c125ca3386513a93278957231fd30135cd52029c517900b11b90951714abf111
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'plan_task/size', 'attribute', 'project', 'live',
        '{"kind": "minutes", "since": 16, "creatable_since": 16, "name": "size", "store_name": "size", "position": 6}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0),
       ('attribute', 'plan_task/skills', 'attribute', 'project', 'live',
        '{"kind": "string[]", "since": 16, "creatable_since": 16, "name": "skills", "store_name": "skills", "position": 7}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0),
       ('attribute', 'plan_task/docs', 'attribute', 'project', 'live',
        '{"kind": "string[]", "since": 16, "creatable_since": 16, "name": "docs", "store_name": "docs", "position": 8}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0);

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'plan_task/size', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'attribute_of', 'supertag', 'plan_task', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'kind', 'value', 'minutes', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'name', 'value', 'size', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'store_name', 'value', 'size', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'position', 'value', '6', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'attribute_of', 'supertag', 'plan_task', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'kind', 'value', 'string[]', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'name', 'value', 'skills', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'store_name', 'value', 'skills', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'position', 'value', '7', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'attribute_of', 'supertag', 'plan_task', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'kind', 'value', 'string[]', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'name', 'value', 'docs', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'store_name', 'value', 'docs', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'position', 'value', '8', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true);

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 16, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 16, "position": 1, "waits_on_person": true}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 16, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 16, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 16, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 16, "position": 5, "since": 12, "creatable_since": 15}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 16, "position": 6, "since": 12, "creatable_since": 15, "parents": ["decision", "ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 16, "position": 7, "since": 13, "creatable_since": 17}'::jsonb
where kind = 'supertag' and id = 'plan_role';

update graph_nodes
set attributes = '{"kind": "string", "since": 14, "creatable_since": 17, "name": "ci_repo", "store_name": "ci_repo", "position": 8}'::jsonb
where kind = 'attribute' and id = 'check/ci_repo';

-- Keep the earlier tuples in history and append each node's new value.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag', 'callout', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('supertag', 'ask', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'creatable_since', 'value', '17', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_repo', 'creatable_since', 'value', '17', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true);
