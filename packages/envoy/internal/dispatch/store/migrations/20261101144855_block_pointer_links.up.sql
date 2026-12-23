-- 20261101144855_block_pointer_links.up.sql
-- replaces: 20261101144855_block_pointer_links.up.sql sha256:28b5021e0cf353c37c278f3df0146918208bb85583a6cad142e29437699c102f
--
-- A typed block's `block[]` attribute is a link of the attribute's kind from the block to each
-- block it names, and the attribute can limit the types it points at. A link to a document's block
-- is listed only while that block has an allowed type, read at each listing, so retyping the
-- target hides or shows the link with no rewrite of the citing document's rows. block_ref_listed
-- reads document_blocks alone, so a pointer into a block of an ask, a comment or a message is
-- listed whatever that block's type. Additive while the previous build serves: a nullable column
-- it neither reads nor writes (its rows keep null: no limit), a function, and the view restated
-- with its block_refs arm filtered.
--
-- This migration adds `block_refs.to_types text[]` with no default, so it rewrites no row.
-- `block_ref_listed(to_types, to_id)` is true if `to_types` is null or no current `document_blocks`
-- row for the target has a type outside it. It filters the `block_refs` arm as the migration
-- restates `graph_edges` from `0142`'s arms. The typed pointer rules are in
-- `pmdoc.CheckBlockPointers` and `refs.pointerPairs`.
--
-- The transaction takes `ACCESS EXCLUSIVE` on `block_refs` for the column and on `graph_edges` for
-- the view: a block index write and a reference read wait behind it. It refuses and rewrites no
-- row.
-- replaces: 20261101144855_block_pointer_links.up.sql sha256:7156dfbfb1cd5bdf64dde86897194484d879a22e212475804680da90756a2a4b
-- replaces: 20261101144855_block_pointer_links.up.sql sha256:4b1fd0243ec698993282144c3e621386129b4cb6889c6e171faa6df73f6a9114
--
-- In the block schema (`pmdoc/schema/blocks.json`), `plan_task` declares `serves`, `needs`,
-- `attests` and `parent` as `block[]`, `check` declares `serves`, and `ask` and `decision` declare
-- `shaped`. A document using them can hold pointer rows. An older build that does not read
-- `to_types` lists them like every other `block_refs` row where it reads `block_refs` itself;
-- where it reads `graph_edges`, it gets the view this migration filters by `block_ref_listed`.

-- The block types the link may point at, the attribute's targets; null points at any block.
alter table block_refs add column to_types text[];

-- Whether a block link is listed: it has no limit, or no current block row of its target has a
-- type outside to_types. A target with no row passes, and falls to the readers' own rule, which
-- lists no edge to an absent block. node_id is hash indexed and not unique, so the test is that
-- no row disagrees rather than that one row agrees.
create function block_ref_listed(to_types text[], to_id text) returns boolean language sql stable as $$
  select $1 is null or not exists (select 1 from document_blocks t where t.node_id = $2 and not (t.type = any($1)))
$$;

-- graph_edges re-stated: 0142's arms, the block_refs arm listing a link only while
-- block_ref_listed holds. A row with no limit is listed without the call, so only a pointer's row
-- pays for the lookup.
create or replace view graph_edges (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq) as
  select from_kind, from_id, kind, to_kind, to_id, created_at, source_seq from refs
  union all
  select 'issue', key, 'child_of', 'issue', parent_key, created_at, null
  from issues where parent_key is not null
  union all
  select 'issue', issue_key, 'blocked_by', 'issue', target_key, created_at, null
  from issue_links where kind = 'blocked_by'
  union all
  select 'artifact', id::text, 'attached_to', 'issue', issue_key, created_at, null
  from artifacts where issue_key is not null
  union all
  select 'ask', k.id::text, 'anchored_to', 'artifact', a.ref_key, k.created_at, null
  from asks k join artifacts a on a.id = coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid)
  union all
  select 'comment', c.id::text, 'anchored_to', 'artifact', a.ref_key, c.created_at, null
  from comments c join artifacts a on a.id = (c.anchor->>'artifact_id')::uuid
  union all
  select 'ask', k.id::text, 'owned_by', 'artifact', a.ref_key, k.created_at, null
  from asks k join artifacts a on a.id = k.artifact_id
  union all
  select 'comment', c.id::text, 'owned_by', 'artifact', a.ref_key, c.created_at, null
  from comments c join artifacts a on a.id = c.artifact_id
  union all
  select 'comment', id::text, 'replies_to', 'comment', reply_to::text, created_at, null
  from comments where reply_to is not null
  union all
  select 'comment', id::text, 'replies_to', 'ask', ask_id::text, created_at, null
  from comments where ask_id is not null
  union all
  select 'message', id::text, 'replies_to', 'message', in_reply_to::text, created_at, null
  from messages where in_reply_to is not null
  union all
  select 'ask', ask_id::text, 'followed_by', 'session', session_id, since, null
  from ask_followers
  union all
  select 'component', c.project_key || '/' || c.id, 'part_of', 'component', c.project_key || '/' || c.parent, s.imported_at, null
  from components c join architecture_snapshots s on s.id = c.snapshot_id
  where c.parent is not null
  union all
  select 'component', d.project_key || '/' || d.from_id, 'depends_on', 'component', d.project_key || '/' || d.to_id, s.imported_at, null
  from component_depends d
  join components c on c.project_key = d.project_key and c.id = d.from_id
  join architecture_snapshots s on s.id = c.snapshot_id
  union all
  select 'issue', m.issue_key, 'affects', 'component', m.project_key || '/' || m.component_id, c.updated_at, null
  from issue_component_members m join issue_components c using (issue_key)
  union all
  select 'block', from_node, kind, to_kind, to_id, created_at, source_seq
  from block_refs
  where to_types is null or block_ref_listed(to_types, to_id)
  union all
  select 'block', d.node_id, 'part_of', 'artifact', a.ref_key, d.created_at, null
  from document_blocks d join artifacts a on a.id = d.artifact_id
  union all
  select 'comment_block', b.node_id, 'part_of', 'comment', b.comment_id::text, b.created_at, null
  from comment_blocks b where b.position is not null
  union all
  select 'message_block', b.node_id, 'part_of', 'message', b.message_id::text, b.created_at, null
  from message_blocks b where b.position is not null
  union all
  select 'comment_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
  from comment_block_refs r
  join comment_blocks b on b.comment_id = r.comment_id and b.block_id = r.block_id
  where b.position is not null
  union all
  select 'message_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
  from message_block_refs r
  join message_blocks b on b.message_id = r.message_id and b.block_id = r.block_id
  where b.position is not null
  union all
  select 'comment', c.id::text, 'replies_to', 'comment_block', c.replies_to_block, c.created_at, null
  from comments c where c.replies_to_block is not null
  union all
  select 'message', m.id::text, 'replies_to', 'message_block', m.replies_to_block, m.created_at, null
  from messages m where m.replies_to_block is not null;
