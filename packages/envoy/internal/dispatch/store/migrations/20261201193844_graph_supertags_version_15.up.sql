-- replaces: 20261201193844_graph_supertags_version_15.up.sql sha256:7d0862fd0d3d22c5e20560430470f404a6035a05ab7d84313a1b78a65e7a5723
-- replaces: 20261201193844_graph_supertags_version_15.up.sql sha256:52b32192184ce040f0ab0a06f4651d2c7fb0e4136cc41d7d2fba784829d2a891
-- replaces: 20261201193844_graph_supertags_version_15.up.sql sha256:7e6a68fdd4dbefb6092a9d5b6ca303a771131e152a14ad1dfd85684042e0a7a1
-- replaces: 20261201193844_graph_supertags_version_15.up.sql sha256:da8864cf3058a08adde549ecea629c948d7d2c719cece1140de81052260b31b4
-- replaces: 20261201193844_graph_supertags_version_15.up.sql sha256:13192147db09c332df17cca278cc0c9d132a51eee1936fb18f87776374e6b804
-- replaces: 20261201193844_graph_supertags_version_15.up.sql sha256:14dbd5150a79a84020d1c1cef015bfd83c3141c75b779018cabd00abcfe3b07c
-- replaces: 20261201193844_graph_supertags_version_15.up.sql sha256:09560597a2e8c0bed98cdfbb5c634a5ae5c485e384af74a4d8341c76f8219d35
update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 15, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 15, "position": 1}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 15, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 15, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 15, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 15, "position": 5, "since": 12, "creatable_since": 15}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 15, "position": 6, "since": 12, "creatable_since": 15, "parents": ["decision", "ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 15, "position": 7, "since": 13, "creatable_since": 16}'::jsonb
where kind = 'supertag' and id = 'plan_role';

-- The staged attribute. The attribute node `check/ci_repo`, which 20261201081635 wrote, is set to
-- its whole attributes, as a bounded write sets a column to a literal: what 20261201081635 left on
-- it, its `creatable_since` at 16 in place of 15. Nothing but a migration writes an attribute node,
-- so that is what it holds, and this rewrites nothing but `creatable_since` (the census says why);
-- the node keeps the `made_at` and `made_by` 20261201081635 gave it. The attribute nodes of
-- `decision`'s eight attributes and of `ask/shaped` keep the `creatable_since` 15 that
-- 20261201081635 gave them, so this migration writes none of them.
update graph_nodes
set attributes = '{"kind": "string", "since": 14, "creatable_since": 16, "name": "ci_repo", "store_name": "ci_repo", "position": 8}'::jsonb
where kind = 'attribute' and id = 'check/ci_repo';

-- The moves, as the tuples they are: a moved attribute is a later value appended under its name,
-- so each block type's newest `version` tuple is the 15 its row now carries, the newest
-- `creatable_since` tuples of `plan_role` and `check/ci_repo` are the 16 their rows carry, and the
-- earlier ones stay in each node's history. The tuples carry this migration's writer and its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'check/ci_repo', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-version-15"}'::jsonb, 0, null, true),
       ('supertag', 'ask', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-version-15"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-version-15"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-version-15"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-version-15"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-version-15"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-version-15"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-version-15"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-version-15"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-version-15"}'::jsonb, 0, null, true);
