-- An issue's embedded text omits the `needs` and `issue` values of its spec's plan tasks, which
-- can name issues that a reader of the spec may not see. `search_without_plan_bindings`
-- (20261225215433) answers Markdown that holds no plan task as it stands, so such an issue keeps
-- its text, its content_hash and its vector.
--
-- `embedding_issue_sources` records the inputs of an issue's text and not the function that builds
-- it, so it is emptied here. The coverage pass that a worker with an embedder runs at its start
-- finds each issue whose stored hash is not the hash of its new text, writes that text and queues
-- it; that write refreshes the issue's row of `search_coverage_issues`.
--
-- A document's windows are built by the server, so each document with a window that holds a plan
-- task is marked owed its windows. A window whose text does not change keeps its vector.
--
-- A server of the release before runs its window arm until the roll ends, and builds windows from
-- the raw Markdown. `embeddings_enqueue_window` therefore cuts the values from a document window
-- too. It sees one window at a time: a task's opening line longer than a window leaves its tail in
-- a window that has no opening line, and that server's write keeps the tail.
--
-- No table is rewritten, and each statement takes ROW EXCLUSIVE at most.
-- The way back is an image rollback; the `.down.sql` returns the function to its earlier text.

create or replace function public.issue_embedding_text(title text, spec text) returns text
language sql immutable parallel safe as $$
  select case
    when spec is null or spec !~ '[^[:space:]]' then title
    else title || E'\n\n' || public.search_without_plan_bindings(spec)
  end
$$;

create or replace function public.embeddings_enqueue_window(p_kind text, p_id text, p_text text, p_covers text[]) RETURNS void
    LANGUAGE plpgsql
    AS $$
declare
  v_text text := case
    when p_kind = 'document_block' and pg_catalog.strpos(p_text, ':::plan_task{') > 0
      then public.search_without_plan_bindings(p_text)
    else p_text
  end;
  v_hash text := encode(sha256(convert_to(v_text, 'UTF8')), 'hex');
begin
  insert into embeddings (kind, id, text_snapshot, content_hash, covers, project_key)
  values (p_kind, p_id, v_text, v_hash, p_covers, embeddings_owner_project_key(p_kind, p_id))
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

delete from public.embedding_issue_sources;

update public.document_block_versions v
   set windows_owed_at = pg_catalog.now()
  from (
    select distinct pg_catalog.split_part(e.id, '#', 1) as artifact_id
      from public.embeddings e
     where e.kind = 'document_block'
       and pg_catalog.strpos(e.text_snapshot, ':::plan_task{') > 0
  ) held
 where v.artifact_id::text = held.artifact_id and v.windows_owed_at is null;
