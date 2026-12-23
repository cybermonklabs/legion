-- 20261109051232_graph_supertags.up.sql
-- replaces: 20261109051232_graph_supertags.up.sql sha256:343caf256b3771cbcbb09056f16a9011692fd7d08a5c24ba903d150d487ca151
-- replaces: 20261109051232_graph_supertags.up.sql sha256:46a171b9076552dd67bd1b778e3611e76d6fe8d52756f622749fe1aedf96c6c6
--
-- A type becomes data. Every supertag of the closed list is a node of the store, and every
-- attribute a supertag holds is a node of its own, tied to its supertag by an `attribute_of`
-- tuple. The server reads these nodes at start and installs the block schema it builds from
-- them (internal/dispatch/pmdoc/schemanodes), so the typed blocks of `pmdoc/schema/blocks.json`
-- are the seed of these rows, and the file is no longer the only place a type exists. The file
-- stays the build's embedded manifest: the process installs it before it reads the store, and
-- pmdoc.Install takes the Proof schema's nodes and marks from it. No route and no
-- command writes one of these nodes; a type changes by a migration, in the release of the binary
-- that handles its version.
--
-- The block schema's own text is copied in below rather than read from the file, because a
-- migration states what the database held at one version and must not change when the file does.
-- The test that holds the two together is
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt: it compares these nodes with
-- blocks.json field by field and fails in either direction, so a change to the file that ships
-- without a migration of its own is caught there.
--
-- It is read as `json` and not as `jsonb`: a JSON object has no order of its own in `jsonb`,
-- which sorts the keys, and an attribute's position is the order its type declares it in, which
-- is the order a typed block's opening line writes its attributes in. `json` keeps the text as
-- written, so `json_each ... with ordinality` reads that order back.
--
-- Run again right after its first run, this file writes the same rows: the node upsert moves
-- every column but `made_at` and `made_by`, as the store's own writer does, to the value the node
-- already holds, and each tuple insert appends only a fact the node does not already carry. Run
-- after a later type migration, the upsert puts the seed's values back on every node it writes:
-- callout, ask, requirement, plan_task and check go back to version 3 and lose what later
-- migrations added to them, such as 20261115130000's `since` and `creatable_since`; decision and
-- reading, which 20261129151022 made block types, go back to supertags that declare none; and each
-- of the seed's attribute nodes loses what later migrations changed on it, such as the
-- `issue_tree_creatable_since` that 20261222135742 sets on plan_task/needs.
-- TestASecondRunOfTheTypeMigrationsLeavesTheSameNodes runs this file, 20261113230000 and
-- 20261115130000 again, in that order, over the store as they left it (openAtTheBackfill), where
-- the two later files write back what this one's second run takes off. The seed records no event,
-- so every tuple it writes carries the `source_event` sentinel 0, whose rows the two repeat keys
-- of 20261109013400 leave alone.
--
-- Each later change to a type is a migration of its own. The store applies pending migrations
-- in version order, and each type migration names the earlier type migration it requires.
--
-- The body's comment above the seed's insert into graph_nodes (`with seed as`) is out of date in
-- two places. It cites "pmdoc/schemanodes/schemanodestest.StoreName": the function is
-- pmdoc/schemanodes.StoreName, and no package schemanodestest exists. It names "the two base
-- attributes every node carries, `visibility` and `state` (graphstore.IsBaseAttribute)":
-- graphstore.IsBaseAttribute names every base attribute (graphstore's baseAttributes), not only
-- those two, and StoreName keeps a store name off each of them. `block_attributes` renames only
-- `visibility` and `state`, and no attribute this seed declares has another base attribute's
-- name, so the store names it writes are the ones StoreName answers for these types.

-- The channel a change to these nodes announces itself on at commit, which each server's
-- reinstall waits on (pmdoc/schemanodes.Channel). A notification carries no payload: the reader
-- reads the whole schema back, and Postgres delivers one notification per channel and payload
-- however many rows a transaction changed, so the seed's 46 node rows wake each process once.
create or replace function block_schema_changed() returns trigger language plpgsql as $$
begin
  perform pg_notify('dispatch_block_schema', '');
  return null;
end $$;

-- Two triggers, because one row trigger's `when` cannot read NEW on a delete nor OLD on an
-- insert. The `when` is what keeps this off the write path of every other node: a block, a
-- comment or a person write tests one column and calls nothing.
drop trigger if exists graph_nodes_block_schema_written on graph_nodes;
create trigger graph_nodes_block_schema_written
after insert or update on graph_nodes
for each row when (new.kind in ('supertag', 'attribute'))
execute function block_schema_changed();

drop trigger if exists graph_nodes_block_schema_removed on graph_nodes;
create trigger graph_nodes_block_schema_removed
after delete on graph_nodes
for each row when (old.kind in ('supertag', 'attribute'))
execute function block_schema_changed();

-- The nodes. One `supertag` node for each name of the closed list and no other, and one
-- `attribute` node for each attribute the block schema declares, whose id is
-- `<supertag>/<store name>` and which carries that store name as `store_name`, beside the name a
-- document writes the attribute under. A supertag the block schema declares carries that type's
-- content rule, who draws it and the schema's version; one it does not declare carries no
-- attribute of its own, and the kinds that move in a later child bring theirs with them.
--
-- An attribute's store name is the kind of the tuple that states one of its values, so it must
-- not be one of the two base attributes every node carries, `visibility` and `state`
-- (graphstore.IsBaseAttribute): a value tuple of either kind reads as the node's own. It is what
-- pmdoc/schemanodes/schemanodestest.StoreName answers: the attribute's own name, except that ask's `state` is
-- stored as `answer_state` and any other attribute named for a base attribute as its type's
-- name, `_` and its own name. The rule is written out in `block_attributes` below rather than
-- taken from Go, as the schema's text is copied in, because a migration states what the
-- database held at one version. TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds
-- every node this writes to StoreName.
with seed as (
  select
    now() as at,
    '{"kind": "system", "id": "block-schema-seed"}'::jsonb as writer,
    $schema${
  "version": 3,
  "types": [
    {
      "name": "callout",
      "content": "block+",
      "render": "host",
      "attributes": {
        "kind": {
          "kind": "enum",
          "choices": ["note", "warning"],
          "default": "note"
        },
        "title": {
          "kind": "string",
          "default": ""
        }
      }
    },
    {
      "name": "ask",
      "content": "paragraph+ bullet_list?",
      "render": "host",
      "attributes": {
        "urgency": {
          "kind": "enum",
          "choices": ["low", "med", "high", "blocking"],
          "default": "med"
        },
        "multiple": {
          "kind": "bool",
          "default": false
        },
        "state": {
          "kind": "enum",
          "choices": ["open", "answered", "resolved"],
          "default": "open",
          "server": true
        },
        "answered_by": {
          "kind": "actor",
          "server": true
        },
        "answered_at": {
          "kind": "timestamp",
          "server": true
        },
        "selected": {
          "kind": "string[]",
          "server": true
        },
        "answer": {
          "kind": "string",
          "server": true
        },
        "invalid": {
          "kind": "string",
          "server": true
        },
        "copied_from": {
          "kind": "string",
          "server": true
        },
        "copied_from_document": {
          "kind": "string",
          "server": true
        }
      }
    },
    {
      "name": "requirement",
      "content": "paragraph+",
      "render": "host",
      "attributes": {}
    },
    {
      "name": "plan_task",
      "content": "paragraph+",
      "render": "host",
      "attributes": {
        "serves": {
          "kind": "block[]",
          "targets": ["requirement"]
        },
        "needs": {
          "kind": "block[]",
          "targets": ["plan_task"],
          "scope": "document"
        }
      }
    },
    {
      "name": "check",
      "content": "paragraph+",
      "render": "host",
      "attributes": {
        "serves": {
          "kind": "block[]",
          "targets": ["requirement"]
        },
        "surface": {
          "kind": "enum",
          "choices": ["browser", "cli", "api"]
        },
        "run": {
          "kind": "string"
        },
        "when": {
          "kind": "enum",
          "choices": ["before_merge", "after_merge", "default_branch"],
          "default": "before_merge"
        },
        "negative_control": {
          "kind": "string"
        }
      }
    }
  ]
}$schema$::json as document
),
supertag_names (name) as (
  -- The closed list of the parent change's specification (R21), and only it: `proposed` is a value
  -- of a node's state and no type, and there is no `agent` supertag, since the role is the agent.
  values ('issue'), ('document'), ('document version'), ('block'), ('callout'), ('ask'),
         ('requirement'), ('plan_task'), ('check'), ('result'), ('decision'), ('reading'),
         ('criterion'), ('constraint'), ('lens'), ('risk'), ('comment'),
         ('message'), ('person'), ('session'), ('role'), ('page'), ('interaction'),
         ('delivery_attempt'), ('component'), ('supertag'), ('attribute')
),
block_types as (
  select
    type.value->>'name' as name,
    jsonb_build_object(
      'block_type', true,
      'content', type.value->>'content',
      'render', type.value->>'render',
      'version', (seed.document->>'version')::int,
      'position', type.ordinality - 1
    ) as attributes
  from seed, json_array_elements(seed.document->'types') with ordinality as type(value, ordinality)
),
block_attributes as (
  select
    type.value->>'name' as type_name,
    store.name as store_name,
    attribute.value::jsonb || jsonb_build_object(
      'name', attribute.key, 'store_name', store.name, 'position', attribute.ordinality - 1
    ) as attributes
  from seed,
       json_array_elements(seed.document->'types') as type(value),
       json_each(type.value->'attributes') with ordinality as attribute(key, value, ordinality),
       lateral (select case
         when attribute.key not in ('visibility', 'state') then attribute.key
         when type.value->>'name' = 'ask' and attribute.key = 'state' then 'answer_state'
         else (type.value->>'name') || '_' || attribute.key
       end) as store(name)
),
nodes as (
  select 'supertag' as kind, names.name as id, 'supertag' as supertag,
         coalesce(types.attributes, '{}'::jsonb) as attributes
  from supertag_names names
  left join block_types types on types.name = names.name
  union all
  select 'attribute', attributes.type_name || '/' || attributes.store_name, 'attribute', attributes.attributes
  from block_attributes attributes
)
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
select nodes.kind, nodes.id, nodes.supertag, 'project', 'live', nodes.attributes, seed.at, seed.writer, 0
from nodes, seed
order by nodes.kind, nodes.id
on conflict (kind, id) do update set
  supertag = excluded.supertag,
  visibility = excluded.visibility,
  state = excluded.state,
  attributes = excluded.attributes,
  source_event = excluded.source_event;

-- The base attributes every node of this store carries, stated as the tuples they are. The node
-- row is the projection of these two, so they are read back off the row this seed just wrote
-- rather than built a second time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select node.kind, node.id, fact.kind, 'value', fact.value, node.made_at, node.made_by, 0, null, true
from graph_nodes node
cross join lateral (values ('visibility', node.visibility), ('state', node.state)) as fact(kind, value)
where node.kind in ('supertag', 'attribute')
  and not exists (
    select 1 from graph_tuples held
    where held.from_kind = node.kind and held.from_id = node.id and held.kind = fact.kind
      and held.to_kind = 'value' and held.to_id = fact.value
      and held.source_event = 0 and held.asserted
  )
order by node.kind, node.id, fact.kind;

-- The values of every attribute a type node carries, stated as the tuples they are: a `value`
-- tuple whose kind is the attribute's name and whose far end is its value, as text. A node row's
-- attributes column is the projection of these tuples (R1), so a reader of the log reads a type's
-- version, an attribute's kind, its choices, its default, whether the server owns it, what it may
-- point at and its scope from the log as the schema reader reads them from the row. A value the
-- seed reads as JSON is written as that JSON's text, a string as itself, so `version` is `3` and
-- `choices` is `["note", "warning"]`.
--
-- The values are read back off the rows this seed just wrote, as the base attributes are, and the
-- tuples carry the `source_event` sentinel 0, which neither repeat key of 20261109013400 covers, so
-- a value of any length is written whole and no index key holds it.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select node.kind, node.id, fact.kind, 'value', fact.value, node.made_at, node.made_by, 0, null, true
from graph_nodes node
cross join lateral (
  select attribute.key, attribute.value #>> '{}' from jsonb_each(node.attributes) as attribute
) as fact(kind, value)
where node.kind in ('supertag', 'attribute')
  and not exists (
    select 1 from graph_tuples held
    where held.from_kind = node.kind and held.from_id = node.id and held.kind = fact.kind
      and held.to_kind = 'value' and held.to_id = fact.value
      and held.source_event = 0 and held.asserted
  )
order by node.kind, node.id, fact.kind;

-- What ties an attribute to its supertag. The id of an attribute node is
-- `<supertag>/<store name>`, and no type name holds a `/`, so the supertag it belongs to is read
-- back from the id here, and from this tuple everywhere else: a reader of the schema follows the
-- tuple, never the spelling of an id.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select node.kind, node.id, 'attribute_of', 'supertag', split_part(node.id, '/', 1),
       node.made_at, node.made_by, 0, null, true
from graph_nodes node
where node.kind = 'attribute'
  and not exists (
    select 1 from graph_tuples held
    where held.from_kind = node.kind and held.from_id = node.id and held.kind = 'attribute_of'
      and held.to_kind = 'supertag' and held.to_id = split_part(node.id, '/', 1)
      and held.source_event = 0 and held.asserted
  )
order by node.id;
