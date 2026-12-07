-- 20261206023400_row_security_question_map_revision_tables.up.sql — row security on the question map's kept revisions (20261203165018), and its bump and trigger functions run as their owner (INFRA-6168).
--
-- The four tables, each with the class of what its rows name (plan D4):
--   - question_document_revisions (artifact_id) and question_version_revisions (artifact_id,
--     number): class D, through the document each row names, via dispatch_artifact_visible, as
--     every other row of a document (its table's own class D migration, 20261128165710 to
--     20261128165727) and
--     reference_excerpt_freshness (20261204150511).
--   - question_owner_revisions (issue_key, else artifact_id, exactly one of them): class O, through
--     the issue when issue_key is set, else through the document no issue owns, via
--     dispatch_issue_or_document_visible, as comment_watermarks, whose rows name an owner the same
--     way (20261128165707_row_security_comment_watermarks). Class I alone would pass no row of a document
--     owner (a project document, an agent conversation's document) to any viewer the fast path
--     does not pass.
--   - question_project_revisions (project_key): class P, its own project column, through
--     dispatch_sees_project, as project_access (20261128165643_row_security_project_access).
--
-- Who reads and writes them. A request reads them under its viewer: the question map
-- (refs.QuestionMap, refs.QuestionMapCopies, refs.ScopeOf) reads the revision of the map's
-- document, of its owner, of its project and of each document a copy is read from, and the stamp
-- of the document's newest version, beside the map, on the request store (api's
-- readSourceQuestionMap); the validator's check (refs.ReadQuestionMapRevisions) reads the
-- revisions a held tag names, on the request store (api's checkQuestionMapNotModified); and the
-- index-time resolver (refs.Reader.Questions) reads the same statements inside the transaction of
-- the write that indexes a text, a request's write under its viewer or a pass on the system pool,
-- and uses only the questions. A tag of kept revisions is sealed and checked only for a reader
-- that sees every project, whom the fast path passes every row (api's getReferenceQuestions,
-- sightBound). No statement of Go writes a row: only the four bumps do, and only the trigger
-- functions call them, after a write of artifact_versions, artifacts, asks, comments,
-- document_blocks, graph_nodes, graph_tuples, messages, project_access or projects, a request's
-- write among them. So each policy holds every request-role statement on these tables to the
-- viewer: a viewer who does not see a document, an issue or a project reads no revision of it.
--
-- Each table gets row security, not forced, and one policy named viewer, for all commands and to
-- public, whose USING and WITH CHECK are the same three arms: the statement does not run as the
-- request role (dispatch_request_role), or the viewer is open while no project is private (the R5
-- fast path), or the class's non-inlined owner-run predicate. Only dispatch_app meets the
-- predicate. The table's owner bypasses row security, which is not forced, so the migrations, the
-- system pool, the functions below and the release before this one, which run as the owner, read
-- and write every row as before, and every other role (the read login) passes the first arm. A
-- policy names no role, so it is made before dispatch_app exists (the last migration of this
-- release makes it, and its grant covers these tables). store.RowSecurityClasses names each
-- table's class and reason, and store.TestEveryTableIsClassedForRowSecurity holds them to the
-- catalog. store's TestARestrictedViewerReadsNoQuestionMapRevisionItDoesNotSee reads each table as
-- a viewer who does not see every project.
--
-- The thirteen functions. A request's write fires the triggers, which run as the request role
-- under row security, and each bump reads, deletes and inserts rows of its key: as its invoker, a
-- bump for a key whose row the writer may not see (a project's revision after its access list
-- changes, a document a raw rename left holding a block address of another document) read none of
-- that key's rows, so it summed them as none and wrote a revision lower than the one it replaced,
-- or its insert met the policy's WITH CHECK and failed the write. The graph_nodes and graph_tuples
-- trigger functions also read artifacts, asks, comments, messages and document_blocks to find the
-- keys a write moves, which as their invoker met the writer's row security too. So each is
-- replaced as security definer, with search_path pinned to pg_catalog, public, as the other
-- owner-run functions of this release are (20261128165628_row_security_functions): a trigger
-- function reads, as the owner, only by the keys its own row's old and new values name, and calls
-- the bumps with those keys alone; a bump reads and writes only the rows of the key it is given.
-- Each returns nothing to its caller, so the caller learns nothing it cannot read. The bumps keep
-- their own two settings (enable_seqscan, enable_bitmapscan), which bound each call to an ordered
-- index scan (20261203165018 says why), and add the search_path. The signatures and the bodies are
-- the ones they replace, word for word, and the triggers stay as they are (20261203165019 to
-- 20261203165027 state them). The role migration takes PUBLIC's EXECUTE from the four bumps, which
-- write a table: only the nine trigger functions, which run as the owner, call three of them.
-- messages is the tenth table, whose trigger function is no function of this migration:
-- 20261203165018 gives the owner bump of a message to messages_search_items_queue, the function of
-- 20261201082432's trigger, which runs as its invoker and reads no table, and on a database that
-- ran 20261203165018's first text to messages_question_revisions, which does the same. Each calls
-- question_owner_bump with its own row's issue keys alone, so the role migration grants
-- dispatch_app EXECUTE on that bump, which runs as its owner. store's
-- TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole holds how each runs, store's
-- TestEveryOwnerRunFunctionThatPublicMayCallWritesNoTable holds the revoke, and store's
-- TestARequestWriteBumpsTheQuestionMapRevisionsOfRowsItDoesNotSee writes, as the request role, a
-- row of each trigger's table.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on its table for the moment it runs, bounded by the runner's lock_timeout and tried
-- again as every lock wait is, and reads no row. CREATE OR REPLACE FUNCTION writes the function's
-- row of pg_proc alone. So the census admits the migration at any table size (pgmigrate's
-- catalog-only kinds). No row is read, rewritten or refused, and the census answers 0. Rollback is
-- an image rollback: the release before this one runs as the owner and meets no policy, and its
-- writes fire the triggers, for which the functions write the rows they wrote before.
--
-- It names no role, so it comes before 20261207104634_dispatch_app_role.

alter table public.question_document_revisions enable row level security;
create policy viewer on public.question_document_revisions for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(question_document_revisions.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(question_document_revisions.artifact_id));

alter table public.question_owner_revisions enable row level security;
create policy viewer on public.question_owner_revisions for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_issue_or_document_visible(question_owner_revisions.issue_key, question_owner_revisions.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_issue_or_document_visible(question_owner_revisions.issue_key, question_owner_revisions.artifact_id));

alter table public.question_project_revisions enable row level security;
create policy viewer on public.question_project_revisions for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (question_project_revisions.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(question_project_revisions.project_key)))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (question_project_revisions.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(question_project_revisions.project_key)));

alter table public.question_version_revisions enable row level security;
create policy viewer on public.question_version_revisions for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(question_version_revisions.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(question_version_revisions.artifact_id));

create or replace function public.question_document_bump(bump_artifact_id uuid) returns void language plpgsql
  security definer set enable_seqscan = off set enable_bitmapscan = off set search_path = pg_catalog, public as $$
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

create or replace function public.question_owner_bump(bump_issue_key text, bump_artifact_id uuid) returns void language plpgsql
  security definer set enable_seqscan = off set enable_bitmapscan = off set search_path = pg_catalog, public as $$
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

create or replace function public.question_project_bump(bump_project_key text) returns void language plpgsql
  security definer set enable_seqscan = off set enable_bitmapscan = off set search_path = pg_catalog, public as $$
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

create or replace function public.question_version_bump(bump_artifact_id uuid, bump_number integer) returns void language plpgsql
  security definer set enable_seqscan = off set enable_bitmapscan = off set search_path = pg_catalog, public as $$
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

create or replace function public.artifact_versions_question_revisions() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public as $$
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

create or replace function public.artifacts_question_revisions() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public as $$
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

create or replace function public.asks_question_revisions() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public as $$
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

create or replace function public.comments_question_revisions() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public as $$
begin
  perform question_owner_bump(old.issue_key, old.artifact_id);
  if tg_op = 'UPDATE' then
    perform question_owner_bump(new.issue_key, new.artifact_id);
  end if;
  return null;
end $$;

create or replace function public.document_blocks_question_revisions() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public as $$
begin
  if tg_op <> 'INSERT' then
    perform question_document_bump(old.artifact_id);
  end if;
  if tg_op <> 'DELETE' then
    perform question_document_bump(new.artifact_id);
  end if;
  return null;
end $$;

create or replace function public.graph_nodes_question_revisions() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public as $$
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

create or replace function public.graph_tuples_question_revisions() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public as $$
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

create or replace function public.project_access_question_revisions() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public as $$
begin
  if tg_op <> 'INSERT' then
    perform question_project_bump(old.project_key);
  end if;
  if tg_op <> 'DELETE' then
    perform question_project_bump(new.project_key);
  end if;
  return null;
end $$;

create or replace function public.projects_question_revisions() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public as $$
begin
  perform question_project_bump(old.key);
  perform question_project_bump(new.key);
  return null;
end $$;
