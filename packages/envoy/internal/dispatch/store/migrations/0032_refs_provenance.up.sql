-- replaces: 0032_refs_provenance.up.sql sha256:1e96a164e62962f4a0b151c0920cc7842cf93cdf1f5c7ad9e7b3dbcb1641977b
-- replaces: 0032_refs_provenance.up.sql sha256:32d7f01fc244b47da6dc16c3eb53b92ac603bcbc82672f4c92a7e8bfb761ba1e
-- 0032_refs_provenance.up.sql
-- Every mention edge written since this migration carries its provenance: the edge type (only
-- 'mentions' is derived from text today), the moment the (from, to) pair first appeared, and,
-- once a write stamps it, its publication position: the events.id of that write, or of the
-- references.published event a late block index appends for a mention no earlier read could list.
-- source_seq is that global events.id, not the per-owner events.seq: it orders edges across issues
-- and documents; ?since= compares with it. refs.Stamp sets it on each edge of a source that has
-- none, after the source's event is appended, and refs.Replacement keeps a surviving edge's
-- created_at and source_seq. An edge that refs.RebuildAll introduces has no event, so its
-- source_seq stays null until a later write of its source stamps it. RebuildAll also marks every
-- document owed a block index, and that pass can stamp a document's mention before a write does,
-- with the id of the references.published event the pass appends. An edge stored before this
-- migration took this migration's time as created_at and a null source_seq, which it keeps until
-- a later write of its source stamps it with that write's events.id or, for a document's mention,
-- until a late block index of the document stamps it with the id of the references.published
-- event that pass appends.
alter table refs
  add column kind text not null default 'mentions',
  add column created_at timestamptz not null default now(),
  add column source_seq bigint;

-- graph_edges casts anchor.artifact_id to uuid on every row of asks and comments; one legacy
-- non-uuid anchor would break every to=artifact query, so refuse the migration instead. Every
-- writer stores artifacts.id there (api/anchors.go resolveAnchor).
do $$
declare
  bad record;
begin
  select 'asks' as source, id, anchor->>'artifact_id' as artifact_id into bad
  from asks
  where anchor->>'artifact_id' is not null
    and anchor->>'artifact_id' !~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
  limit 1;
  if found then
    raise exception '0032_refs_provenance: %.% anchor.artifact_id % is not a uuid', bad.source, bad.id, bad.artifact_id;
  end if;
  select 'comments' as source, id, anchor->>'artifact_id' as artifact_id into bad
  from comments
  where anchor->>'artifact_id' is not null
    and anchor->>'artifact_id' !~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
  limit 1;
  if found then
    raise exception '0032_refs_provenance: %.% anchor.artifact_id % is not a uuid', bad.source, bad.id, bad.artifact_id;
  end if;
end $$;

-- Each structural arm of graph_edges filters on one of these; the expression indexes match the
-- arm's select list so a to_id or from_id predicate pushed into the arm hits an index.
create index issues_parent_key on issues (parent_key) where parent_key is not null;
create index artifacts_issue_key on artifacts (issue_key) where issue_key is not null;
create index artifacts_id_text on artifacts ((id::text));
create index asks_id_text on asks ((id::text));
create index asks_anchor_artifact on asks ((coalesce(block_artifact_id, (anchor->>'artifact_id')::uuid)));
create index asks_artifact_id on asks (artifact_id) where artifact_id is not null;
create index comments_id_text on comments ((id::text));
create index comments_anchor_artifact on comments (((anchor->>'artifact_id')::uuid));
create index comments_artifact_id on comments (artifact_id) where artifact_id is not null;
create index comments_reply_to_text on comments ((reply_to::text));
create index comments_ask_id_text on comments ((ask_id::text));
create index messages_id_text on messages ((id::text));
create index messages_in_reply_to_text on messages ((in_reply_to::text));
create index ask_followers_ask_id_text on ask_followers ((ask_id::text));

-- The one edge relation. Mentions come from refs; every structural relation is read from the
-- column that owns it, typed by kind. Artifact targets are ref_key (`<IssueKey|Project>/<slug>`),
-- the address refs stores; artifact sources are the artifact uuid, the address the reconcile
-- writes on the from side. Structural edges carry no source_seq.
create view graph_edges (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq) as
  select from_kind, from_id, kind, to_kind, to_id, created_at, source_seq from refs
  union all
  select 'issue', key, 'child_of', 'issue', parent_key, created_at, null
  from issues where parent_key is not null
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
  from ask_followers;
