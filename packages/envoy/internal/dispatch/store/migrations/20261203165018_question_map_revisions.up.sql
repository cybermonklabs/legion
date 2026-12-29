-- replaces: 20261203165018_question_map_revisions.up.sql sha256:e1b5d4fa6545e51a61eb16565cb75c40406b4df84f4c60482e45333452618c63
-- replaces: 20261203165018_question_map_revisions.up.sql sha256:9cd32f9ab126753aadae7ab10dc3938d17d174a1ed950ec4823321b1abd0b783
-- replaces: 20261203165018_question_map_revisions.up.sql sha256:c600c2bf636e95edec0df170cdbe25db8365dad8d8ae0262b908b70589d12222
-- replaces: 20261203165018_question_map_revisions.up.sql sha256:2adf978ab70a82ee455b824a1bd809168738a5d091fbf8d446ba707c7e96f476
set local lock_timeout = '500ms';

create table question_document_revisions (
  artifact_id uuid not null,
  weight bigint not null,
  xid xid8 not null default pg_current_xact_id()
) with (autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_threshold = 1000, autovacuum_vacuum_insert_threshold = 1000, autovacuum_vacuum_cost_delay = 0);
create index question_document_revisions_key on question_document_revisions (artifact_id, xid);

create table question_owner_revisions (
  issue_key text,
  artifact_id uuid,
  weight bigint not null,
  xid xid8 not null default pg_current_xact_id(),
  constraint question_owner_revisions_one_owner check ((issue_key is null) <> (artifact_id is null))
) with (autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_threshold = 1000, autovacuum_vacuum_insert_threshold = 1000, autovacuum_vacuum_cost_delay = 0);
create index question_owner_revisions_issue_key on question_owner_revisions (issue_key, xid) where issue_key is not null;
create index question_owner_revisions_artifact_id on question_owner_revisions (artifact_id, xid) where artifact_id is not null;

create table question_project_revisions (
  project_key text not null,
  weight bigint not null,
  xid xid8 not null default pg_current_xact_id()
) with (autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_threshold = 1000, autovacuum_vacuum_insert_threshold = 1000, autovacuum_vacuum_cost_delay = 0);
create index question_project_revisions_key on question_project_revisions (project_key, xid);

create table question_version_revisions (
  artifact_id uuid not null,
  number integer not null,
  weight bigint not null,
  xid xid8 not null default pg_current_xact_id()
) with (autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_threshold = 1000, autovacuum_vacuum_insert_threshold = 1000, autovacuum_vacuum_cost_delay = 0);
create index question_version_revisions_key on question_version_revisions (artifact_id, number, xid);
create function question_document_bump(bump_artifact_id uuid) returns void language plpgsql
  set enable_seqscan = off set enable_bitmapscan = off as $$
begin
  if bump_artifact_id is null then
    return;
  end if;
  -- bump:probe
  perform 1 from question_document_revisions r where r.artifact_id = $1 and r.xid = pg_current_xact_id();
  -- end:probe
  if found then
    return;
  end if;
  -- bump:fold
  with candidates as (
    select r.ctid as tid from question_document_revisions r where r.artifact_id = $1 order by r.xid limit 16
  ), locked as materialized (
    select r.ctid as tid from question_document_revisions r
    where r.ctid = any (array(select c.tid from candidates c))
    for update skip locked
  ), folded as (
    delete from question_document_revisions r where r.ctid = any (array(select l.tid from locked l)) returning r.weight
  )
  insert into question_document_revisions (artifact_id, weight)
  select $1, 1 + coalesce(sum(f.weight), 0) from folded f;
  -- end:fold
end $$;

-- An owner is an issue's key or the document that owns the asks and comments of no issue: the
-- first non-null argument names it, and a call naming neither does nothing.
create function question_owner_bump(bump_issue_key text, bump_artifact_id uuid) returns void language plpgsql
  set enable_seqscan = off set enable_bitmapscan = off as $$
begin
  if bump_issue_key is not null then
    -- bump:issue-probe
    perform 1 from question_owner_revisions r where r.issue_key = $1 and r.xid = pg_current_xact_id();
    -- end:issue-probe
    if found then
      return;
    end if;
    -- bump:issue-fold
    with candidates as (
      select r.ctid as tid from question_owner_revisions r where r.issue_key = $1 order by r.xid limit 16
    ), locked as materialized (
      select r.ctid as tid from question_owner_revisions r
      where r.ctid = any (array(select c.tid from candidates c))
      for update skip locked
    ), folded as (
      delete from question_owner_revisions r where r.ctid = any (array(select l.tid from locked l)) returning r.weight
    )
    insert into question_owner_revisions (issue_key, weight)
    select $1, 1 + coalesce(sum(f.weight), 0) from folded f;
    -- end:issue-fold
  elsif bump_artifact_id is not null then
    -- bump:artifact-probe
    perform 1 from question_owner_revisions r where r.artifact_id = $2 and r.xid = pg_current_xact_id();
    -- end:artifact-probe
    if found then
      return;
    end if;
    -- bump:artifact-fold
    with candidates as (
      select r.ctid as tid from question_owner_revisions r where r.artifact_id = $2 order by r.xid limit 16
    ), locked as materialized (
      select r.ctid as tid from question_owner_revisions r
      where r.ctid = any (array(select c.tid from candidates c))
      for update skip locked
    ), folded as (
      delete from question_owner_revisions r where r.ctid = any (array(select l.tid from locked l)) returning r.weight
    )
    insert into question_owner_revisions (artifact_id, weight)
    select $2, 1 + coalesce(sum(f.weight), 0) from folded f;
    -- end:artifact-fold
  end if;
end $$;

create function question_project_bump(bump_project_key text) returns void language plpgsql
  set enable_seqscan = off set enable_bitmapscan = off as $$
begin
  if bump_project_key is null then
    return;
  end if;
  -- bump:probe
  perform 1 from question_project_revisions r where r.project_key = $1 and r.xid = pg_current_xact_id();
  -- end:probe
  if found then
    return;
  end if;
  -- bump:fold
  with candidates as (
    select r.ctid as tid from question_project_revisions r where r.project_key = $1 order by r.xid limit 16
  ), locked as materialized (
    select r.ctid as tid from question_project_revisions r
    where r.ctid = any (array(select c.tid from candidates c))
    for update skip locked
  ), folded as (
    delete from question_project_revisions r where r.ctid = any (array(select l.tid from locked l)) returning r.weight
  )
  insert into question_project_revisions (project_key, weight)
  select $1, 1 + coalesce(sum(f.weight), 0) from folded f;
  -- end:fold
end $$;

create function question_version_bump(bump_artifact_id uuid, bump_number integer) returns void language plpgsql
  set enable_seqscan = off set enable_bitmapscan = off as $$
begin
  if bump_artifact_id is null or bump_number is null then
    return;
  end if;
  -- bump:probe
  perform 1 from question_version_revisions r where r.artifact_id = $1 and r.number = $2 and r.xid = pg_current_xact_id();
  -- end:probe
  if found then
    return;
  end if;
  -- bump:fold
  with candidates as (
    select r.ctid as tid from question_version_revisions r where r.artifact_id = $1 and r.number = $2 order by r.xid limit 16
  ), locked as materialized (
    select r.ctid as tid from question_version_revisions r
    where r.ctid = any (array(select c.tid from candidates c))
    for update skip locked
  ), folded as (
    delete from question_version_revisions r where r.ctid = any (array(select l.tid from locked l)) returning r.weight
  )
  insert into question_version_revisions (artifact_id, number, weight)
  select $1, $2, 1 + coalesce(sum(f.weight), 0) from folded f;
  -- end:fold
end $$;

-- artifact_versions: the document, and the stamp of each slot the write leaves or takes. An
-- update that renumbers or moves a version moves both slots, and one that rewrites its markdown
-- moves its own; an update of summary, renamed_by_delete, accepted_from or the file columns alone
-- is none (the trigger's column list and WHEN clause).
create function artifact_versions_question_revisions() returns trigger language plpgsql as $$
begin
  if tg_op <> 'INSERT' then
    perform question_document_bump(old.artifact_id);
    perform question_version_bump(old.artifact_id, old.number);
  end if;
  if tg_op <> 'DELETE' then
    perform question_document_bump(new.artifact_id);
    perform question_version_bump(new.artifact_id, new.number);
  end if;
  return null;
end $$;

-- artifacts: the document, and the owner issue where the row is, or was, its issue's primary
-- spec, which a map reads as the scope of a source that names no document. A move of a document
-- that is no issue's primary spec moves the document alone: no other map reads its issue.
create function artifacts_question_revisions() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    perform question_owner_bump(new.issue_key, null);
    return null;
  end if;
  perform question_document_bump(old.id);
  if tg_op = 'DELETE' then
    if old.is_primary then
      perform question_owner_bump(old.issue_key, null);
    end if;
    return null;
  end if;
  perform question_document_bump(new.id);
  if old.is_primary is distinct from new.is_primary or old.issue_key is distinct from new.issue_key then
    if old.is_primary then
      perform question_owner_bump(old.issue_key, null);
    end if;
    if new.is_primary then
      perform question_owner_bump(new.issue_key, null);
    end if;
  end if;
  return null;
end $$;

-- asks: the documents the ask names (its block's, its anchor's, its owner's), on each side of the
-- write, and the owner on a delete. An update that changes the document or the issue the ask names
-- also moves the owner of each side that names no document, since that side's scope was its issue's
-- primary spec: an answer or a reword of such an ask moves nothing, and a move of an ask between
-- two documents moves those two documents alone.
create function asks_question_revisions() returns trigger language plpgsql as $$
declare
  old_anchored uuid;
  new_anchored uuid;
begin
  if tg_op <> 'INSERT' then
    old_anchored := case when pg_input_is_valid(old.anchor ->> 'artifact_id', 'uuid') then (old.anchor ->> 'artifact_id')::uuid end;
    perform question_document_bump(old.block_artifact_id);
    perform question_document_bump(old_anchored);
    perform question_document_bump(old.artifact_id);
  end if;
  if tg_op <> 'DELETE' then
    new_anchored := case when pg_input_is_valid(new.anchor ->> 'artifact_id', 'uuid') then (new.anchor ->> 'artifact_id')::uuid end;
    perform question_document_bump(new.block_artifact_id);
    perform question_document_bump(new_anchored);
    perform question_document_bump(new.artifact_id);
  end if;
  if tg_op = 'DELETE' then
    perform question_owner_bump(old.issue_key, old.artifact_id);
  elsif tg_op = 'UPDATE' and (old.block_artifact_id is distinct from new.block_artifact_id
      or (old.anchor ->> 'artifact_id') is distinct from (new.anchor ->> 'artifact_id')
      or old.artifact_id is distinct from new.artifact_id
      or old.issue_key is distinct from new.issue_key) then
    if old.block_artifact_id is null and old_anchored is null and old.artifact_id is null then
      perform question_owner_bump(old.issue_key, null);
    end if;
    if new.block_artifact_id is null and new_anchored is null and new.artifact_id is null then
      perform question_owner_bump(new.issue_key, null);
    end if;
  end if;
  return null;
end $$;

-- comments: the owner each side of a change of the reply chain names, and the owner of a comment
-- removed. A new comment changes no existing source's scope, and a delete mark is an update of its
-- body and deleted_at, which no map read reads.
create function comments_question_revisions() returns trigger language plpgsql as $$
begin
  perform question_owner_bump(old.issue_key, old.artifact_id);
  if tg_op = 'UPDATE' then
    perform question_owner_bump(new.issue_key, new.artifact_id);
  end if;
  return null;
end $$;

-- document_blocks: the document of a block row that holds a stored address, which the copy
-- statement joins to a copy tuple whatever the row's type. A block index pass writes many rows of
-- one document in one transaction, which the once-per-transaction probe makes one bump of it.
create function document_blocks_question_revisions() returns trigger language plpgsql as $$
begin
  if tg_op <> 'INSERT' then
    perform question_document_bump(old.artifact_id);
  end if;
  if tg_op <> 'DELETE' then
    perform question_document_bump(new.artifact_id);
  end if;
  return null;
end $$;

-- graph_nodes: a node reserved for its author (or no longer reserved) changes what a reader may
-- see of the thing the node stands for, so the keys of that thing move. An artifact node is the
-- document whose ref_key is the node's id, read through artifacts_ref_key_key. An ask node is the
-- ask's documents and its owner, read by the ask's id through asks_id_text, so that a map of
-- another owner that copies the ask, whose tag names the ask's document, moves too. A comment or
-- message node is that row's owner, read through comments_id_text or messages_id_text. Each read
-- is one probe of a unique key, for each of the node's at most two sides (a primary-key update
-- names two), and each side bumps at most four keys. The ask's anchor is read as
-- store.CastableUUID reads it. A node whose row is not there yet moves nothing here: the ask's own
-- insert moves its documents, and a new source changes no tag that has read it.
create function graph_nodes_question_revisions() returns trigger language plpgsql as $$
declare
  kinds text[];
  ids text[];
  side integer;
  held record;
  anchored uuid;
begin
  if tg_op = 'INSERT' then
    kinds := array[new.kind];
    ids := array[new.id];
  elsif tg_op = 'DELETE' then
    kinds := array[old.kind];
    ids := array[old.id];
  elsif old.kind = new.kind and old.id = new.id then
    kinds := array[new.kind];
    ids := array[new.id];
  else
    kinds := array[old.kind, new.kind];
    ids := array[old.id, new.id];
  end if;
  for side in 1 .. array_length(kinds, 1) loop
    if kinds[side] = 'artifact' then
      for held in select a.id from artifacts a where a.ref_key = ids[side] loop
        perform question_document_bump(held.id);
      end loop;
    elsif kinds[side] = 'ask' then
      for held in select k.issue_key, k.artifact_id, k.block_artifact_id, k.anchor ->> 'artifact_id' as anchor_artifact from asks k where k.id::text = ids[side] loop
        anchored := case when pg_input_is_valid(held.anchor_artifact, 'uuid') then held.anchor_artifact::uuid end;
        perform question_document_bump(held.block_artifact_id);
        perform question_document_bump(anchored);
        perform question_document_bump(held.artifact_id);
        perform question_owner_bump(held.issue_key, held.artifact_id);
      end loop;
    elsif kinds[side] = 'comment' then
      for held in select c.issue_key, c.artifact_id from comments c where c.id::text = ids[side] loop
        perform question_owner_bump(held.issue_key, held.artifact_id);
      end loop;
    elsif kinds[side] = 'message' then
      for held in select m.issue_key from messages m where m.id::text = ids[side] loop
        perform question_owner_bump(held.issue_key, null);
      end loop;
    end if;
  end loop;
  return null;
end $$;

-- graph_tuples: a copy tuple moves the copying document, found through the document_blocks rows
-- that hold the tuple's from node, which is the join the map's copy statement makes, so a document
-- whose stored block address no longer begins with its current ref_key (a raw rename) is found as
-- the map finds it. The copied ask's document and owner do not move: the source's map reads no copy
-- tuple of another document.
create function graph_tuples_question_revisions() returns trigger language plpgsql as $$
declare
  held record;
begin
  if tg_op <> 'INSERT' then
    for held in select b.artifact_id from document_blocks b where b.node_kind = old.from_kind and b.node_address = old.from_id loop
      perform question_document_bump(held.artifact_id);
    end loop;
  end if;
  if tg_op = 'INSERT' or (tg_op = 'UPDATE' and (old.from_kind is distinct from new.from_kind or old.from_id is distinct from new.from_id)) then
    for held in select b.artifact_id from document_blocks b where b.node_kind = new.from_kind and b.node_address = new.from_id loop
      perform question_document_bump(held.artifact_id);
    end loop;
  end if;
  return null;
end $$;
create or replace function messages_search_items_queue() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    if old.issue_key is not null then
      insert into search_items_queue (kind, item_id) values ('message', old.id::text);
    end if;
  elsif tg_op = 'INSERT' then
    if new.issue_key is not null then
      insert into search_items_queue (kind, item_id) values ('message', new.id::text);
    end if;
  elsif old.issue_key is not null or new.issue_key is not null then
    insert into search_items_queue (kind, item_id) values ('message', new.id::text);
  end if;
  if tg_op = 'DELETE' then
    perform question_owner_bump(old.issue_key, null);
  elsif tg_op = 'UPDATE' and old.issue_key is distinct from new.issue_key then
    perform question_owner_bump(old.issue_key, null);
    perform question_owner_bump(new.issue_key, null);
  end if;
  return null;
end $$;

-- project_access: the project of a row listed, unlisted or moved.
create function project_access_question_revisions() returns trigger language plpgsql as $$
begin
  if tg_op <> 'INSERT' then
    perform question_project_bump(old.project_key);
  end if;
  if tg_op <> 'DELETE' then
    perform question_project_bump(new.project_key);
  end if;
  return null;
end $$;

-- projects: the project, where its owner or its visibility, the access its record holds, changes.
create function projects_question_revisions() returns trigger language plpgsql as $$
begin
  perform question_project_bump(old.key);
  perform question_project_bump(new.key);
  return null;
end $$;
