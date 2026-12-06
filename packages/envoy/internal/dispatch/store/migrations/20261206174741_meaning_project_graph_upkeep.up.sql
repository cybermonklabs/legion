-- 20261206174741_meaning_project_graph_upkeep.up.sql — same-transaction upkeep for candidate 2.
--
-- Admission uses embeddings_owner_project_key(kind, id), never embeddings.project_key. A vector
-- whose node is not author-only belongs in its owner's project partition, or in meaning_exact_rows
-- when the owner resolves to no project. Author-only vectors belong in neither table: search reads
-- them exactly for their author. Moving or revoking a vector deletes it from its old partition.
--
-- Lock protocol. Every placement first takes pg_advisory_xact_lock(7302, lock_key), where lock_key
-- is hashtext(node_kind || ':' || node_id). These are the node kind and address refs.VisibleKind
-- reads: issue key, artifact ref_key, or comment/ask/message UUID. Identity lookup alone precedes
-- the lock; vector, owner-project and node-visibility reads follow it, in fresh statements. A hash
-- collision only serializes unrelated items. Statement triggers collect keys from transition
-- tables, lock distinct nodes in ascending (lock_key, node_kind COLLATE "C", node_id COLLATE "C")
-- order, then read and reconcile rows. They lock a newly inserted node even when it has no vector,
-- closing the first-node/first-vector race. They take no graph_nodes row lock in the reverse order.
--
-- Embedding triggers cover INSERT, UPDATE (only changed kind/id/model/vector/covers/project label
-- rows are reconciled), DELETE and TRUNCATE. Node triggers cover INSERT, DELETE and changes of
-- kind/id/visibility/project_key. Owner triggers cover INSERT and DELETE, plus UPDATE of the
-- fields read by the owner rule: issues.project_key; artifacts.project_key/issue_key/ref_key;
-- comments.issue_key/artifact_id; asks.issue_key/artifact_id/block_artifact_id; messages.issue_key.
-- Identity changes are covered too. An issue change also reconciles its comments, asks and messages;
-- an artifact change also reconciles comments and asks owned by that document. These lookups select
-- affected embedding keys, not vectors. Only meaning_project_graph_sync decides their placement,
-- under the same lock as embedding and node changes. No queue, mark or asynchronous upkeep is used.
--
-- Fill. No migration calls the fill. meaning_project_graph_fill reads at most 1,000 embedding keys
-- per call by default, in primary-key order, and stores its cursor. Each call's locks end
-- at commit. Run CALL meaning_project_graph_fill_all() outside a transaction block: it repeats
-- batches and commits each one, reporting cumulative counts. Then run
-- SELECT meaning_project_graph_require_complete(): it raises unless the cursor is done and the
-- differences count is zero. The differences count compares both derived tables with embeddings,
-- using the live owner function and node visibility in one snapshot. It detects missing/extra
-- graph rows, wrong partitions or vector/model/covers, and missing/extra exact-row keys.
--
-- All statements here create functions, a procedure or triggers; none runs the fill or reads
-- existing rows at migration time. CREATE TRIGGER takes SHARE ROW EXCLUSIVE on its table for the
-- catalog write, not for a backfill. The new graph_nodes triggers deliberately remain outside
-- pgmigrate's reviewedTriggers for this measurement candidate.

-- Resolve only the node's identity here, before locking. An absent artifact has no owner project;
-- its provisional identity cannot admit it to a graph. Artifact insertion reconciles its windows.
create function public.meaning_project_graph_node(p_kind text, p_id text, out node_kind text, out node_id text)
language sql stable as $$
  select case p_kind when 'issue' then 'issue' when 'document_block' then 'artifact' when 'comment_block' then 'comment'
                     when 'ask_part' then 'ask' when 'message_block' then 'message' end,
         case p_kind when 'issue' then p_id
                     when 'document_block' then coalesce((
                       select a.ref_key from public.artifacts a
                        where a.id = case when split_part(p_id, '#', 1) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                                          then split_part(p_id, '#', 1)::uuid end),
                       'missing-artifact/' || split_part(p_id, '#', 1))
                     else split_part(split_part(p_id, '#', 1), '/', 2) end
$$;

create function public.meaning_project_graph_lock_key(p_node_kind text, p_node_id text) returns integer
language sql immutable strict as $$ select hashtext(p_node_kind || ':' || p_node_id) $$;

-- Each branch keeps the literal kind predicate needed by embeddings_window_owner.
create function public.meaning_project_graph_rows(p_node_kind text, p_node_id text)
returns table (kind text, id text)
language sql stable as $$
  select e.kind, e.id from public.embeddings e
   where p_node_kind = 'issue' and e.kind = 'issue' and e.id = p_node_id
  union all
  select e.kind, e.id from public.artifacts a
    join public.embeddings e on e.kind = 'document_block' and split_part(e.id, '#', 1) = a.id::text
   where p_node_kind = 'artifact' and a.ref_key = p_node_id
  union all
  select e.kind, e.id from public.embeddings e
   where p_node_kind = 'comment' and e.kind = 'comment_block' and split_part(e.id, '#', 1) = 'comment/' || p_node_id
  union all
  select e.kind, e.id from public.embeddings e
   where p_node_kind = 'ask' and e.kind = 'ask_part' and split_part(e.id, '#', 1) = 'ask/' || p_node_id
  union all
  select e.kind, e.id from public.embeddings e
   where p_node_kind = 'message' and e.kind = 'message_block' and split_part(e.id, '#', 1) = 'message/' || p_node_id
$$;

-- The only placement decision. Re-read every value after the lock, including when an embedding
-- was deleted. Looking up the old location by (kind,id) also handles incorrect project labels.
create function public.meaning_project_graph_sync(p_kind text, p_id text, p_node_kind text, p_node_id text) returns boolean
language plpgsql as $$
declare
  v_node_kind text;
  v_node_id text;
  v_project text;
  v_model text;
  v_embedding vector;
  v_covers text[];
  v_wanted boolean;
begin
  perform pg_advisory_xact_lock(7302, public.meaning_project_graph_lock_key(p_node_kind, p_node_id));
  select n.node_kind, n.node_id into v_node_kind, v_node_id
    from public.meaning_project_graph_node(p_kind, p_id) n;
  -- A concurrent artifact creation/rename can change the identity used to choose the lock.
  -- Do not acquire a new key out of order or decide visibility under the old key.
  if v_node_kind is distinct from p_node_kind or v_node_id is distinct from p_node_id then
    raise exception using errcode = '40001', message = 'meaning graph node identity changed; retry the transaction';
  end if;
  select e.model, e.embedding, e.covers into v_model, v_embedding, v_covers
    from public.embeddings e where e.kind = p_kind and e.id = p_id;
  v_wanted := found and v_embedding is not null
    and p_kind in ('issue', 'document_block', 'comment_block', 'ask_part', 'message_block');
  if v_wanted then
    v_project := public.embeddings_owner_project_key(p_kind, p_id);
    select not exists (select 1 from public.graph_nodes n
                        where n.kind = v_node_kind and n.id = v_node_id and n.visibility = 'author')
      into v_wanted;
  end if;
  delete from public.meaning_project_graph
   where kind = p_kind and id = p_id
     and (not v_wanted or v_project is null or project_key <> v_project);
  if not v_wanted or v_project is not null then
    delete from public.meaning_exact_rows where kind = p_kind and id = p_id;
  end if;
  if not v_wanted then
    return false;
  elsif v_project is null then
    insert into public.meaning_exact_rows (kind, id) values (p_kind, p_id) on conflict do nothing;
  else
    perform public.meaning_project_graph_partition(v_project);
    insert into public.meaning_project_graph (kind, id, project_key, model, embedding, covers)
    values (p_kind, p_id, v_project, v_model, v_embedding, v_covers)
    on conflict (kind, id, project_key) do update
      set model = excluded.model, embedding = excluded.embedding, covers = excluded.covers
      where meaning_project_graph.model is distinct from excluded.model
         or meaning_project_graph.embedding is distinct from excluded.embedding
         or meaning_project_graph.covers is distinct from excluded.covers;
  end if;
  return true;
end;
$$;

-- p_rows contains embedding identities; p_nodes contains node identities, including absent-vector
-- nodes. Collect and lock the complete set before the first sync, in the order documented above.
create function public.meaning_project_graph_refresh(p_rows jsonb, p_nodes jsonb default '[]'::jsonb) returns bigint
language plpgsql as $$
declare
  v_targets jsonb;
  v_node record;
  v_row record;
  v_placed bigint := 0;
begin
  select coalesce(jsonb_agg(jsonb_build_object('kind', r.kind, 'id', r.id,
    'node_kind', n.node_kind, 'node_id', n.node_id)), '[]'::jsonb) into v_targets
    from jsonb_to_recordset(p_rows) r(kind text, id text)
    cross join lateral public.meaning_project_graph_node(r.kind, r.id) n;
  for v_node in
    select locks.kind, locks.id, public.meaning_project_graph_lock_key(locks.kind, locks.id) as lock_key
      from (select r.node_kind as kind, r.node_id as id
              from jsonb_to_recordset(v_targets) r(kind text, id text, node_kind text, node_id text)
            union
            select n.kind, n.id from jsonb_to_recordset(p_nodes) n(kind text, id text)) locks
     where locks.kind is not null and locks.id is not null
     order by lock_key, locks.kind collate "C", locks.id collate "C"
  loop
    perform pg_advisory_xact_lock(7302, v_node.lock_key);
  end loop;
  -- Re-enumerate a node's vectors after all waits, including a first vector that has just committed.
  for v_row in
    select r.kind, r.id, r.node_kind, r.node_id
      from (select r.kind, r.id, r.node_kind, r.node_id
              from jsonb_to_recordset(v_targets) r(kind text, id text, node_kind text, node_id text)
            union
            select r.kind, r.id, n.kind, n.id from jsonb_to_recordset(p_nodes) n(kind text, id text)
              cross join lateral public.meaning_project_graph_rows(n.kind, n.id) r) r
     order by public.meaning_project_graph_lock_key(r.node_kind, r.node_id),
              r.node_kind collate "C", r.node_id collate "C", r.kind collate "C", r.id collate "C"
  loop
    if public.meaning_project_graph_sync(v_row.kind, v_row.id, v_row.node_kind, v_row.node_id) then
      v_placed := v_placed + 1;
    end if;
  end loop;
  return v_placed;
end;
$$;

create function public.meaning_project_graph_embeddings_changed() returns trigger
language plpgsql as $$
declare
  v_rows jsonb;
begin
  if tg_op = 'INSERT' then
    select coalesce(jsonb_agg(jsonb_build_object('kind', n.kind, 'id', n.id)), '[]'::jsonb) into v_rows
      from embedding_new n where n.kind in ('issue', 'document_block', 'comment_block', 'ask_part', 'message_block');
  elsif tg_op = 'DELETE' then
    select coalesce(jsonb_agg(jsonb_build_object('kind', o.kind, 'id', o.id)), '[]'::jsonb) into v_rows
      from embedding_old o where o.kind in ('issue', 'document_block', 'comment_block', 'ask_part', 'message_block');
  else
    select coalesce(jsonb_agg(jsonb_build_object('kind', r.kind, 'id', r.id)), '[]'::jsonb) into v_rows
      from (select coalesce(n.kind, o.kind) as kind, coalesce(n.id, o.id) as id
              from embedding_new n full join embedding_old o using (kind, id)
             where n.id is null or o.id is null or n.model is distinct from o.model
                or n.embedding is distinct from o.embedding or n.covers is distinct from o.covers
                or n.project_key is distinct from o.project_key) r
     where r.kind in ('issue', 'document_block', 'comment_block', 'ask_part', 'message_block');
  end if;
  perform public.meaning_project_graph_refresh(v_rows);
  return null;
end;
$$;

create function public.meaning_project_graph_nodes_changed() returns trigger
language plpgsql as $$
declare
  v_nodes jsonb;
begin
  if tg_op = 'INSERT' then
    select coalesce(jsonb_agg(jsonb_build_object('kind', n.kind, 'id', n.id)), '[]'::jsonb) into v_nodes
      from node_new n where n.kind in ('issue', 'artifact', 'comment', 'ask', 'message');
  elsif tg_op = 'DELETE' then
    select coalesce(jsonb_agg(jsonb_build_object('kind', o.kind, 'id', o.id)), '[]'::jsonb) into v_nodes
      from node_old o where o.kind in ('issue', 'artifact', 'comment', 'ask', 'message');
  else
    select coalesce(jsonb_agg(jsonb_build_object('kind', r.kind, 'id', r.id)), '[]'::jsonb) into v_nodes
      from (select distinct changes.kind, changes.id from (
              (select kind, id, visibility, project_key from node_new except select kind, id, visibility, project_key from node_old)
              union
              (select kind, id, visibility, project_key from node_old except select kind, id, visibility, project_key from node_new)
            ) changes) r
     where r.kind in ('issue', 'artifact', 'comment', 'ask', 'message');
  end if;
  perform public.meaning_project_graph_refresh('[]'::jsonb, v_nodes);
  return null;
end;
$$;

-- Identify dependencies, not projects: the existing owner function remains the only owner rule.
create function public.meaning_project_graph_owner_rows(p_table text, p_ids text[])
returns table (kind text, id text)
language plpgsql stable as $$
begin
  if p_table = 'issues' then
    return query select r.kind, r.id from unnest(p_ids) owner(id)
      cross join lateral public.meaning_project_graph_rows('issue', owner.id) r;
    return query select r.kind, r.id from public.comments c
      cross join lateral public.meaning_project_graph_rows('comment', c.id::text) r where c.issue_key = any(p_ids);
    return query select r.kind, r.id from public.asks k
      cross join lateral public.meaning_project_graph_rows('ask', k.id::text) r where k.issue_key = any(p_ids);
    return query select r.kind, r.id from public.messages m
      cross join lateral public.meaning_project_graph_rows('message', m.id::text) r where m.issue_key = any(p_ids);
  elsif p_table = 'artifacts' then
    return query select e.kind, e.id from public.embeddings e
      where e.kind = 'document_block' and split_part(e.id, '#', 1) = any(p_ids);
    return query select r.kind, r.id from public.comments c
      cross join lateral public.meaning_project_graph_rows('comment', c.id::text) r where c.artifact_id = any(p_ids::uuid[]);
    return query select r.kind, r.id from public.asks k
      cross join lateral public.meaning_project_graph_rows('ask', k.id::text) r
      where coalesce(k.artifact_id, k.block_artifact_id) = any(p_ids::uuid[]);
  else
    return query select r.kind, r.id from unnest(p_ids) owner(id)
      cross join lateral public.meaning_project_graph_rows(
        case p_table when 'comments' then 'comment' when 'asks' then 'ask' when 'messages' then 'message' end, owner.id) r;
  end if;
end;
$$;

-- Transition tables have the same names on all five owner tables. Only the PK name and the
-- watched-column comparison vary; the dynamic SQL below uses those fixed identifiers alone.
create function public.meaning_project_graph_owners_changed() returns trigger
language plpgsql as $$
declare
  v_identity text := 'id';
  v_node_kind text;
  v_changed text;
  v_ids text[];
  v_rows jsonb;
  v_nodes jsonb;
begin
  case tg_table_name
    when 'issues' then
      v_identity := 'key';
      v_node_kind := 'issue';
      v_changed := 'n.project_key is distinct from o.project_key';
    when 'artifacts' then
      v_node_kind := 'artifact';
      v_changed := 'n.project_key is distinct from o.project_key or n.issue_key is distinct from o.issue_key or n.ref_key is distinct from o.ref_key';
    when 'comments' then
      v_node_kind := 'comment';
      v_changed := 'n.issue_key is distinct from o.issue_key or n.artifact_id is distinct from o.artifact_id';
    when 'asks' then
      v_node_kind := 'ask';
      v_changed := 'n.issue_key is distinct from o.issue_key or n.artifact_id is distinct from o.artifact_id or n.block_artifact_id is distinct from o.block_artifact_id';
    when 'messages' then
      v_node_kind := 'message';
      v_changed := 'n.issue_key is distinct from o.issue_key';
  end case;
  if tg_op = 'INSERT' then
    execute format('select array_agg(n.%I::text) from owner_new n', v_identity) into v_ids;
  elsif tg_op = 'DELETE' then
    execute format('select array_agg(o.%I::text) from owner_old o', v_identity) into v_ids;
  else
    execute format('select array_agg(coalesce(n.%1$I, o.%1$I)::text) from owner_new n full join owner_old o using (%1$I) where n.%1$I is null or o.%1$I is null or %2$s',
      v_identity, v_changed) into v_ids;
  end if;
  if coalesce(cardinality(v_ids), 0) = 0 then
    return null;
  end if;
  if tg_table_name = 'artifacts' then
    if tg_op = 'INSERT' then
      select coalesce(jsonb_agg(jsonb_build_object('kind', 'artifact', 'id', n.ref_key)), '[]'::jsonb) into v_nodes
        from owner_new n where n.id = any(v_ids::uuid[]);
    elsif tg_op = 'DELETE' then
      select coalesce(jsonb_agg(jsonb_build_object('kind', 'artifact', 'id', o.ref_key)), '[]'::jsonb) into v_nodes
        from owner_old o where o.id = any(v_ids::uuid[]);
    else
      select coalesce(jsonb_agg(jsonb_build_object('kind', 'artifact', 'id', refs.ref_key)), '[]'::jsonb) into v_nodes
        from (select ref_key from owner_new where id = any(v_ids::uuid[])
              union select ref_key from owner_old where id = any(v_ids::uuid[])) refs;
    end if;
  else
    select jsonb_agg(jsonb_build_object('kind', v_node_kind, 'id', owner.id)) into v_nodes from unnest(v_ids) owner(id);
  end if;
  select coalesce(jsonb_agg(jsonb_build_object('kind', r.kind, 'id', r.id)), '[]'::jsonb) into v_rows
    from public.meaning_project_graph_owner_rows(tg_table_name, v_ids) r;
  perform public.meaning_project_graph_refresh(v_rows, v_nodes);
  return null;
end;
$$;

create function public.meaning_project_graph_embeddings_truncated() returns trigger
language plpgsql as $$
begin
  truncate public.meaning_project_graph, public.meaning_exact_rows;
  return null;
end;
$$;

-- Read a bounded primary-key batch, then let refresh sort its item locks. Sorting the whole
-- corpus by lock hash on every batch would repeatedly scan every embedding during a large fill.
create function public.meaning_project_graph_fill(p_limit integer default 1000,
  out examined bigint, out placed bigint, out kept_out bigint, out done boolean)
language plpgsql as $$
declare
  v_cursor public.meaning_project_graph_fill_state%rowtype;
  v_rows jsonb;
begin
  if p_limit is null or p_limit < 1 then
    raise exception 'meaning graph fill batch size must be positive';
  end if;
  insert into public.meaning_project_graph_fill_state (singleton) values (true) on conflict do nothing;
  select * into v_cursor from public.meaning_project_graph_fill_state where singleton for update;
  examined := 0;
  placed := 0;
  kept_out := 0;
  done := v_cursor.done;
  if done then
    return;
  end if;
  perform public.meaning_project_graph_partition(p.key) from public.projects p order by p.key;
  select coalesce(jsonb_agg(jsonb_build_object('kind', batch.kind, 'id', batch.id)
    order by batch.kind, batch.id), '[]'::jsonb) into v_rows
    from (select e.kind, e.id from public.embeddings e
           where e.kind in ('issue', 'document_block', 'comment_block', 'ask_part', 'message_block')
             and (e.kind, e.id) > (coalesce(v_cursor.last_kind, ''), coalesce(v_cursor.last_id, ''))
           order by e.kind, e.id limit p_limit) batch;
  examined := jsonb_array_length(v_rows);
  placed := public.meaning_project_graph_refresh(v_rows);
  kept_out := examined - placed;
  done := examined < p_limit;
  if examined > 0 then
    v_cursor.last_kind := v_rows -> -1 ->> 'kind';
    v_cursor.last_id := v_rows -> -1 ->> 'id';
  end if;
  update public.meaning_project_graph_fill_state s
     set last_kind = v_cursor.last_kind, last_id = v_cursor.last_id, done = meaning_project_graph_fill.done
   where s.singleton;
end;
$$;

create procedure public.meaning_project_graph_fill_all()
language plpgsql as $$
declare
  v_batch record;
  v_examined bigint := 0;
  v_placed bigint := 0;
  v_kept_out bigint := 0;
begin
  loop
    select * into v_batch from public.meaning_project_graph_fill();
    v_examined := v_examined + v_batch.examined;
    v_placed := v_placed + v_batch.placed;
    v_kept_out := v_kept_out + v_batch.kept_out;
    commit;
    exit when v_batch.done;
  end loop;
  raise notice 'meaning graph fill complete: examined %, placed %, kept_out %', v_examined, v_placed, v_kept_out;
end;
$$;

create function public.meaning_project_graph_differences() returns bigint
language sql stable as $$
  with wanted as materialized (
    select public.embeddings_owner_project_key(e.kind, e.id) as project_key,
           e.kind, e.id, e.model, e.embedding, e.covers
      from public.embeddings e
      cross join lateral public.meaning_project_graph_node(e.kind, e.id) node
     where e.kind in ('issue', 'document_block', 'comment_block', 'ask_part', 'message_block')
       and e.embedding is not null
       and not exists (select 1 from public.graph_nodes n
                        where n.kind = node.node_kind and n.id = node.node_id and n.visibility = 'author')
  ), graph_differences as (
    select count(*) as count from (select * from wanted where project_key is not null) w
      full join public.meaning_project_graph g on g.project_key = w.project_key and g.kind = w.kind and g.id = w.id
     where w.id is null or g.id is null or g.model is distinct from w.model
        or g.covers is distinct from w.covers or g.embedding is distinct from w.embedding
  ), exact_differences as (
    select count(*) as count from (select kind, id from wanted where project_key is null) w
      full join public.meaning_exact_rows x on x.kind = w.kind and x.id = w.id
     where w.id is null or x.id is null
  )
  select g.count + x.count from graph_differences g cross join exact_differences x
$$;

create function public.meaning_project_graph_require_complete() returns void
language plpgsql as $$
declare
  v_differences bigint;
begin
  if not exists (select 1 from public.meaning_project_graph_fill_state s where s.singleton and s.done) then
    raise exception 'meaning graph fill is incomplete: call meaning_project_graph_fill_all() outside a transaction block';
  end if;
  v_differences := public.meaning_project_graph_differences();
  if v_differences <> 0 then
    raise exception 'meaning graph fill is incomplete: % graph or exact-row differences', v_differences;
  end if;
end;
$$;

create trigger meaning_project_graph_embedding_inserted after insert on public.embeddings
  referencing new table as embedding_new for each statement execute function public.meaning_project_graph_embeddings_changed();
create trigger meaning_project_graph_embedding_updated after update on public.embeddings
  referencing old table as embedding_old new table as embedding_new for each statement execute function public.meaning_project_graph_embeddings_changed();
create trigger meaning_project_graph_embedding_deleted after delete on public.embeddings
  referencing old table as embedding_old for each statement execute function public.meaning_project_graph_embeddings_changed();
create trigger meaning_project_graph_embeddings_truncated after truncate on public.embeddings
  for each statement execute function public.meaning_project_graph_embeddings_truncated();

create trigger meaning_project_graph_node_inserted after insert on public.graph_nodes
  referencing new table as node_new for each statement execute function public.meaning_project_graph_nodes_changed();
create trigger meaning_project_graph_node_updated after update on public.graph_nodes
  referencing old table as node_old new table as node_new for each statement execute function public.meaning_project_graph_nodes_changed();
create trigger meaning_project_graph_node_deleted after delete on public.graph_nodes
  referencing old table as node_old for each statement execute function public.meaning_project_graph_nodes_changed();

create trigger meaning_project_graph_issues_inserted after insert on public.issues
  referencing new table as owner_new for each statement execute function public.meaning_project_graph_owners_changed();
create trigger meaning_project_graph_issues_updated after update on public.issues
  referencing old table as owner_old new table as owner_new for each statement execute function public.meaning_project_graph_owners_changed();
create trigger meaning_project_graph_issues_deleted after delete on public.issues
  referencing old table as owner_old for each statement execute function public.meaning_project_graph_owners_changed();

create trigger meaning_project_graph_artifacts_inserted after insert on public.artifacts
  referencing new table as owner_new for each statement execute function public.meaning_project_graph_owners_changed();
create trigger meaning_project_graph_artifacts_updated after update on public.artifacts
  referencing old table as owner_old new table as owner_new for each statement execute function public.meaning_project_graph_owners_changed();
create trigger meaning_project_graph_artifacts_deleted after delete on public.artifacts
  referencing old table as owner_old for each statement execute function public.meaning_project_graph_owners_changed();

create trigger meaning_project_graph_comments_inserted after insert on public.comments
  referencing new table as owner_new for each statement execute function public.meaning_project_graph_owners_changed();
create trigger meaning_project_graph_comments_updated after update on public.comments
  referencing old table as owner_old new table as owner_new for each statement execute function public.meaning_project_graph_owners_changed();
create trigger meaning_project_graph_comments_deleted after delete on public.comments
  referencing old table as owner_old for each statement execute function public.meaning_project_graph_owners_changed();

create trigger meaning_project_graph_asks_inserted after insert on public.asks
  referencing new table as owner_new for each statement execute function public.meaning_project_graph_owners_changed();
create trigger meaning_project_graph_asks_updated after update on public.asks
  referencing old table as owner_old new table as owner_new for each statement execute function public.meaning_project_graph_owners_changed();
create trigger meaning_project_graph_asks_deleted after delete on public.asks
  referencing old table as owner_old for each statement execute function public.meaning_project_graph_owners_changed();

create trigger meaning_project_graph_messages_inserted after insert on public.messages
  referencing new table as owner_new for each statement execute function public.meaning_project_graph_owners_changed();
create trigger meaning_project_graph_messages_updated after update on public.messages
  referencing old table as owner_old new table as owner_new for each statement execute function public.meaning_project_graph_owners_changed();
create trigger meaning_project_graph_messages_deleted after delete on public.messages
  referencing old table as owner_old for each statement execute function public.meaning_project_graph_owners_changed();
