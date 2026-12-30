-- replaces: 20261109120000_embeddings_project_key.up.sql sha256:e86839498810ebef895189cee858c4525755dae5264817254fa6987e8f764e5c
-- replaces: 20261109120000_embeddings_project_key.up.sql sha256:ab529794147bb1852571fd87e002144d4fd56baf23a747f7ee4c708aa314c320
-- replaces: 20261109120000_embeddings_project_key.up.sql sha256:da890c4149e380ef4814456514aeb013d3ecefda66fe93e0eef336ecad5ad848
-- replaces: 20261109120000_embeddings_project_key.up.sql sha256:3ec6a872c553d3dae69881519081c5931517b11fe142ee0d5f49653bdc7e1bae
-- Measured on the load-test deployment's own database with this column and this index in place
-- (1,107,674 embedded rows, 723,015 of them comment windows; LOOP 703,365 / LGA 14,850 /
-- LGB 2,400 / LGC 1,600 / LGD 800 windows), one scoped comment arm per project:
--
--   LGD, 800 windows      embeddings_kind_project, exact sort   800 of 800 rows   13.7 ms
--                         (the arm answered 2 of 800 before)                      (225 ms)
--   LGC, 1,600 windows    embeddings_kind_project, 1,000 kept   1,000 rows        22.8 ms
--   LGA, 14,850 windows   bitmap scan of embeddings_kind_project, 1,000 kept      195.1 ms
--   LOOP, 120,000 rows    embeddings_cosine, the predicate inside the iterative
--                         scan                                  1,000 rows        289.7 ms
--
-- So the planner holds two good plans and picks between them on its own statistics: an exact
-- read of one small project's rows, and the HNSW iterative scan for a large one. It never
-- chooses the HNSW index while the predicate sits above the candidate limit, which is why the
-- predicate had to come down onto the row.
alter table embeddings add column project_key text;

-- embeddings_owner_project_key is the project of the item an embeddings row stands for, read
-- from that item, and null where the item is gone or its kind owns no project. It is the one
-- place that rule is written: the two write functions below call it, and 20261109120100's fill
-- labels the stored rows with it.
--
-- The rules are the five meaning arms' own project predicates, which this column replaces, each
-- taken from api/search.go's searchQueryMeaningBody as it stood before:
--
--   issue           i.project_key                              of the issue whose key is the id
--   document_block  p.key, where p.key = a.project_key         of the artifact whose window it is
--   comment_block   coalesce(i.project_key, p.key)             of the comment's issue, else of
--                                                              the document it is anchored to
--   message_block   i.project_key                              of the message's issue
--   ask_part        coalesce(i.project_key, p.key)             of the ask's issue, else of the
--                                                              document holding its block
--
-- The arms reached projects p through `join projects p on p.key = a.project_key`, so p.key is
-- a.project_key wherever the artifact exists and null where it does not; this reads the column
-- and leaves the join out, which answers the same value for one less probe per row.
--
-- A window's id is "<owner key>#<the first block it covers>", and the owner key is the artifact
-- id for a document's window and "<kind>/<uuid>" for a comment's, a message's or an ask's
-- (refs.ItemKind.WindowOwnerKey). The cast of either is guarded by the same regex
-- store.CanonicalUUID spells out, so an id in any other shape resolves to no item and a null
-- project rather than answering SQLSTATE 22P02 for the whole write.
create function embeddings_owner_project_key(p_kind text, p_id text) returns text
language plpgsql stable as $$
declare
  v_owner text := split_part(p_id, '#', 1);
  v_uuid uuid;
begin
  if p_kind = 'issue' then
    return (select i.project_key from issues i where i.key = p_id);
  end if;
  if p_kind = 'document_block' then
    v_uuid := case when v_owner ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                   then v_owner::uuid end;
    return (select a.project_key from artifacts a where a.id = v_uuid);
  end if;
  v_uuid := case when split_part(v_owner, '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                 then split_part(v_owner, '/', 2)::uuid end;
  if p_kind = 'comment_block' then
    return (select coalesce(i.project_key, a.project_key)
              from comments c
              left join issues i on i.key = c.issue_key
              left join artifacts a on a.id = c.artifact_id
             where c.id = v_uuid);
  elsif p_kind = 'message_block' then
    return (select i.project_key from messages m join issues i on i.key = m.issue_key where m.id = v_uuid);
  elsif p_kind = 'ask_part' then
    return (select coalesce(i.project_key, a.project_key)
              from asks k
              left join issues i on i.key = k.issue_key
              left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
             where k.id = v_uuid);
  end if;
  return null;
end;
$$;

-- embeddings_enqueue is 0151's, with project_key written beside the text and kept in step with
-- it: the whole-text path, which the two issue triggers of 0140 call. The upsert sets it on the
-- row it inserts and again on a text change, under the same guard as every other column - a
-- write that leaves the text as it was writes nothing at all - so a row already labelled keeps
-- its label, its vector, its retry state and its wait exactly as a no-op upsert left them
-- before this migration.
create or replace function embeddings_enqueue(p_kind text, p_id text, p_text text) returns void
language plpgsql as $$
declare
  v_hash text := encode(sha256(convert_to(p_text, 'UTF8')), 'hex');
begin
  insert into embeddings (kind, id, text_snapshot, content_hash, project_key)
  values (p_kind, p_id, p_text, v_hash, embeddings_owner_project_key(p_kind, p_id))
  on conflict (kind, id) do update
    set text_snapshot = excluded.text_snapshot,
        content_hash = excluded.content_hash,
        project_key = excluded.project_key,
        attempt_count = 0,
        confirmed_failures = 0,
        next_attempt_at = now(),
        dead = false,
        dead_model = null,
        pending_since = now()
    where embeddings.content_hash is distinct from excluded.content_hash;
  if found then
    perform pg_notify('dispatch_embeddings', '');
  end if;
end;
$$;

-- embeddings_enqueue_window is 20261102233625's, with project_key written the same way. Its
-- signature is unchanged, so refs.writeWindows' one statement is unchanged too and the release
-- before this one keeps writing labelled rows through it (this file's header says why that
-- matters).
create or replace function embeddings_enqueue_window(p_kind text, p_id text, p_text text, p_covers text[]) returns void
language plpgsql as $$
declare
  v_hash text := encode(sha256(convert_to(p_text, 'UTF8')), 'hex');
begin
  insert into embeddings (kind, id, text_snapshot, content_hash, covers, project_key)
  values (p_kind, p_id, p_text, v_hash, p_covers, embeddings_owner_project_key(p_kind, p_id))
  on conflict (kind, id) do update
    set text_snapshot = excluded.text_snapshot,
        content_hash = excluded.content_hash,
        covers = excluded.covers,
        project_key = excluded.project_key,
        attempt_count = 0,
        confirmed_failures = 0,
        next_attempt_at = now(),
        dead = false,
        dead_model = null,
        pending_since = now()
    where embeddings.content_hash is distinct from excluded.content_hash;
  if found then
    perform pg_notify('dispatch_embeddings', '');
  end if;
end;
$$;
