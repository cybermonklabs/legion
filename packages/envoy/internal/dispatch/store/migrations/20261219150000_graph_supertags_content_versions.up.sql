-- 20261219150000_graph_supertags_content_versions.up.sql
--
-- The block schema moves from version 18 to 19. `pmdoc/schema/blocks.json` declares version 19, the
-- version of the release that reads a requirement, plan task, check or reading whose children keep
-- `block+`, the wider content rule, and break the type's own `paragraph+`. Each of the four types
-- keeps `paragraph+` as its content rule and its own `since` and `creatable_since`, and gains the
-- entry `"content_versions": {"block+": {"since": 19, "creatable_since": null}}`: a build reads such
-- a block from version 19 and no build creates one, at any version, while `creatable_since` is null.
-- So no raise of the version for another element makes the shape creatable; the release that
-- creates it sets the number.
--
-- The raise keeps uncreatable the elements version 18 stages: the type `plan_role`, read from
-- version 13, `check`'s attributes `ci_repo` and `branches`, read from versions 14 and 18, and
-- `plan_task`'s attributes `size` and `issue`, read from versions 16 and 17, each created from
-- version 19 as 20261211221433 and 20261212000635 left them. A raise of the version by a change that
-- is not an element's writer sets that element's `creatable_since` to the new version plus one where
-- it stands at the new version or below, and this release writes none of them: this migration moves
-- the `creatable_since` of the type node `plan_role` and of the attribute nodes `check/ci_repo`,
-- `check/branches`, `plan_task/size` and `plan_task/issue` from 19 to 20 and leaves their `since` as
-- it was. A store at version 19 whose nodes kept 19 would have every build of this release create
-- them. `plan_role`'s attributes `type` and `model` carry no element versions and follow their type.
-- Every other element's `creatable_since` is 16 or below, so the rule moves none of them, and
-- version 19 makes nothing creatable.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes, not
-- the file, so the change reaches a store only as a migration, in the release of the binary that
-- handles its version (20261109051232). Every block type's supertag node carries the version of the
-- schema the store holds, and the schema the nodes build takes the highest of them, so each of the
-- eight block types goes to 19, not one alone (requireEveryBlockTypeCarriesVersion in
-- cmd/dispatch/supertag_nodes_test.go).
--
-- This migration requires 20261211221433_graph_supertags_check_branches and
-- 20261212000635_graph_supertags_plan_task_size_creatable_19 applied first, for the order of the
-- versions and the waiting type: it writes on each type node the whole attributes 20261211221433
-- left on it, `ask`'s `waits_on_person: true` and `reading`'s parents among them, with the values it
-- moves, and on `plan_task/size` what 20261212000635 left. No migration between those and this one
-- writes a type or attribute node. Every later type migration that rewrites a block type's whole
-- attributes carries the four `content_versions` entries forward, as each carries `ask`'s
-- `waits_on_person`.
--
-- The rows are stated here rather than read from the file, since a migration states what the
-- database held at one version and must not change when the file does;
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds what it leaves to the file, the null
-- of each entry's `creatable_since` included, and
-- TestTheContentVersionsMigrationOverTheReleaseBeforeLeavesTheFilesSchema applies it over a
-- backfilled store of the release before.
--
-- Locks. The updates take ROW EXCLUSIVE on graph_nodes and a row lock on each of the twelve nodes
-- they name, by primary key; the inserts of the tuples take ROW EXCLUSIVE on graph_tuples. None
-- blocks a read, and no route or command writes a type or attribute node
-- (requireNoRouteOrCommandWritesAType in cmd/dispatch/supertag_nodes_test.go), so no request waits
-- on those row locks. It reads no table and rewrites no application row.
--
-- Rolling deploy. A build of version 12 to 18 reads a store above its own version with the read that
-- skips a key its build does not declare (schemanodes' schemaReadOptions), so it skips
-- `content_versions`, installs the store's schema at its own version (pmdoc.Install) and keeps the
-- four types at `paragraph+`: it goes on refusing a list in any of them, and reads a document that
-- holds one as a document outside its schema. At version 19 the strict read would refuse the key and
-- fail the install, which is why the version rises with the entries. The way back is the image
-- alone, and the store stays at version 19: the build before reads it as above, and a later return
-- to this release finds the migration recorded and runs nothing.
--
-- It runs once, as the runner applies every file, in one transaction under the runner's lock and
-- statement timeouts, and the triggers of 20261109051232 announce the change at its commit, so every
-- running server installs the new version at once. It joins no second run (typeMigrations in
-- cmd/dispatch/supertag_nodes_test.go); a manual second run appends a second tuple of each value and
-- leaves the nodes as they were. Every row carries now(), the start of the runner's transaction, so
-- each node's newest tuples order after the ones earlier migrations stamped; the `source_event`
-- sentinel 0, since the migration records no event; and a writer of its own, so a reader of the store
-- can tell its rows from the seed's and from the earlier type migrations'.

-- The version and the entries. Each update sets a block type's supertag node to its whole attributes
-- as a literal: what 20261211221433 left on it, with the version at 19 in place of 18, the
-- `content_versions` entry on `requirement`, `plan_task`, `check` and `reading`, and on `plan_role`
-- its `creatable_since` at 20 in place of 19. Nothing but a migration writes a type node, so that is
-- what each holds.
update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 19, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 19, "position": 1, "waits_on_person": true}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "content_versions": {"block+": {"since": 19, "creatable_since": null}}, "render": "host", "version": 19, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "content_versions": {"block+": {"since": 19, "creatable_since": null}}, "render": "host", "version": 19, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "content_versions": {"block+": {"since": 19, "creatable_since": null}}, "render": "host", "version": 19, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 19, "position": 5, "since": 12, "creatable_since": 15}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "content_versions": {"block+": {"since": 19, "creatable_since": null}}, "render": "host", "version": 19, "position": 6, "since": 12, "creatable_since": 15, "parents": ["decision", "ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 19, "position": 7, "since": 13, "creatable_since": 20}'::jsonb
where kind = 'supertag' and id = 'plan_role';

-- The staged attributes. Each attribute node is set to its whole attributes as a literal: what
-- 20261211221433, or for `plan_task/size` 20261212000635, left on it, its `creatable_since` at 20 in
-- place of 19. Each keeps the `made_at` and `made_by` the migration that added it gave it.
update graph_nodes
set attributes = '{"kind": "string", "since": 14, "creatable_since": 20, "name": "ci_repo", "store_name": "ci_repo", "position": 8}'::jsonb
where kind = 'attribute' and id = 'check/ci_repo';

update graph_nodes
set attributes = '{"kind": "string", "since": 18, "creatable_since": 20, "name": "branches", "store_name": "branches", "position": 9}'::jsonb
where kind = 'attribute' and id = 'check/branches';

update graph_nodes
set attributes = '{"kind": "minutes", "since": 16, "creatable_since": 20, "name": "size", "store_name": "size", "position": 6}'::jsonb
where kind = 'attribute' and id = 'plan_task/size';

update graph_nodes
set attributes = '{"kind": "issue", "since": 17, "creatable_since": 20, "name": "issue", "store_name": "issue", "position": 9}'::jsonb
where kind = 'attribute' and id = 'plan_task/issue';

-- The moves and the entries, as the tuples they are: a moved attribute is a later value appended
-- under its name, so each block type's newest `version` tuple is the 19 its row now carries, the
-- newest `creatable_since` tuples of `plan_role` and the four attribute nodes are the 20 their rows
-- carry, and each widened type's `content_versions` tuple is its entry as Postgres prints the jsonb
-- value (requireTypeNodeValuesAreTheirTuples compares the two); the earlier tuples stay in each
-- node's history. The tuples carry this migration's writer and its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'check/branches', 'creatable_since', 'value', '20', now(), '{"kind": "system", "id": "block-schema-content-versions"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_repo', 'creatable_since', 'value', '20', now(), '{"kind": "system", "id": "block-schema-content-versions"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/issue', 'creatable_since', 'value', '20', now(), '{"kind": "system", "id": "block-schema-content-versions"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'creatable_since', 'value', '20', now(), '{"kind": "system", "id": "block-schema-content-versions"}'::jsonb, 0, null, true),
       ('supertag', 'ask', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-content-versions"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-content-versions"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'content_versions', 'value', '{"block+": {"since": 19, "creatable_since": null}}', now(), '{"kind": "system", "id": "block-schema-content-versions"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-content-versions"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-content-versions"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'creatable_since', 'value', '20', now(), '{"kind": "system", "id": "block-schema-content-versions"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-content-versions"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'content_versions', 'value', '{"block+": {"since": 19, "creatable_since": null}}', now(), '{"kind": "system", "id": "block-schema-content-versions"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-content-versions"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'content_versions', 'value', '{"block+": {"since": 19, "creatable_since": null}}', now(), '{"kind": "system", "id": "block-schema-content-versions"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-content-versions"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'content_versions', 'value', '{"block+": {"since": 19, "creatable_since": null}}', now(), '{"kind": "system", "id": "block-schema-content-versions"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-content-versions"}'::jsonb, 0, null, true);
