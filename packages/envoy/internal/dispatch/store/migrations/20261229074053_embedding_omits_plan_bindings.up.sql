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
-- task is marked owed its windows. A window whose text does not change keeps its vector. The
-- window arm of a build from before this release clears the mark too, and writes the windows with
-- the values: a mark that such a build takes during a roll repairs nothing.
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
