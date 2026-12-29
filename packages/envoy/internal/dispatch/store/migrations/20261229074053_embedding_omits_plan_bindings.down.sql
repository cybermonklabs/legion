-- Return an issue's embedded text to its title and its whole spec, plan task values included, and
-- `embeddings_enqueue_window` to the text it is given.
-- An image rollback does not need this file. The recorded inputs are emptied again because they do
-- not name the function that built the text. The next start of a worker with an embedder then
-- embeds the affected issues again with the values in their text.

create or replace function public.issue_embedding_text(title text, spec text) returns text
language sql immutable parallel safe as $$
  select case when spec is null or spec !~ '[^[:space:]]' then title else title || E'\n\n' || spec end
$$;

create or replace function public.embeddings_enqueue_window(p_kind text, p_id text, p_text text, p_covers text[]) RETURNS void
    LANGUAGE plpgsql
    AS $$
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

delete from public.embedding_issue_sources;
