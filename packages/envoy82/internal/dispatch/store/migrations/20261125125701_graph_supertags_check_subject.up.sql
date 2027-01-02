-- replaces: 20261125125701_graph_supertags_check_subject.up.sql sha256:62571a5dda3b5be584c7ffc092a1403686b5d8a0cd047c34f1aa2dff80547c2d
-- replaces: 20261125125701_graph_supertags_check_subject.up.sql sha256:631287242fe76770f4ed3794e10ecd6b970b04610ce42393dcf515f0f09fc7c0
-- replaces: 20261125125701_graph_supertags_check_subject.up.sql sha256:6d6eaa92e4a0a45857f51519b4b162d568bc133dacf7030720449da1f96ab183
-- replaces: 20261125125701_graph_supertags_check_subject.up.sql sha256:ed60c5d6ad3ed272182cc2a120468e9ee4afa4bd07442f70a6ff2874e9acf289
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'check/subject', 'attribute', 'project', 'live',
        '{"kind": "enum", "choices": ["code", "production", "graph"], "since": 6, "creatable_since": 7, "name": "subject", "store_name": "subject", "position": 6}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0),
       ('attribute', 'check/program', 'attribute', 'project', 'live',
        '{"kind": "string", "since": 6, "creatable_since": 7, "name": "program", "store_name": "program", "position": 7}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0);

-- Each node's facts as the tuples they are, as the seed states an attribute node's: its two base
-- attributes, the `attribute_of` tuple that ties it to `check` (a reader of the schema follows
-- this tuple, never the spelling of the node's id, so without it the node is no attribute of any
-- type), and a `value` tuple for each value its row carries, whose kind is the value's name and
-- whose far end is the value as text: a string as itself, any other JSON value as its text, so the
-- choices read `["code", "production", "graph"]`, as 20261109051232 writes an enum's choices. Each
-- carries the node's time and writer.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'check/subject', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true),
       ('attribute', 'check/subject', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true),
       ('attribute', 'check/subject', 'attribute_of', 'supertag', 'check', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true),
       ('attribute', 'check/subject', 'choices', 'value', '["code", "production", "graph"]', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true),
       ('attribute', 'check/subject', 'creatable_since', 'value', '7', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true),
       ('attribute', 'check/subject', 'kind', 'value', 'enum', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true),
       ('attribute', 'check/subject', 'name', 'value', 'subject', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true),
       ('attribute', 'check/subject', 'position', 'value', '6', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true),
       ('attribute', 'check/subject', 'since', 'value', '6', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true),
       ('attribute', 'check/subject', 'store_name', 'value', 'subject', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true),
       ('attribute', 'check/program', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true),
       ('attribute', 'check/program', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true),
       ('attribute', 'check/program', 'attribute_of', 'supertag', 'check', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true),
       ('attribute', 'check/program', 'creatable_since', 'value', '7', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true),
       ('attribute', 'check/program', 'kind', 'value', 'string', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true),
       ('attribute', 'check/program', 'name', 'value', 'program', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true),
       ('attribute', 'check/program', 'position', 'value', '7', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true),
       ('attribute', 'check/program', 'since', 'value', '6', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true),
       ('attribute', 'check/program', 'store_name', 'value', 'program', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true);

-- The version. The seed wrote the schema's version on every block type's supertag node, and the
-- schema the nodes build takes the highest of them. Each one moves to 6, not `check` alone, so
-- every type node goes on carrying the version of the schema the store holds, as 20261123080000
-- left them. A bounded write sets a column to a literal, so each node's whole attributes are
-- written out: what 20261109051232, 20261113230000, 20261115130000 and 20261123080000 left on it,
-- its version moved from 5 to 6. Nothing but a migration writes a type node, so that is what each
-- holds, and this rewrites nothing but the version (the census says why). A supertag that
-- declares no block type carries no version and is left alone.
update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 6, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 6, "position": 1}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 6, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 6, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 6, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

-- The move, as the tuple it is: a moved attribute is a later value appended under its name, so
-- each block type's newest `version` tuple is the 6 its row now carries and the earlier ones stay
-- in its history. The tuples carry this migration's writer and its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag', 'ask', 'version', 'value', '6', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '6', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '6', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '6', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '6', now(), '{"kind": "system", "id": "block-schema-check-subject"}'::jsonb, 0, null, true);
