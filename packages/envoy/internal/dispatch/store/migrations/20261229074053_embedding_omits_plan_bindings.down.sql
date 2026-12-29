-- Return an issue's embedded text to its title and its whole spec, plan task values included.
-- An image rollback does not need this file. The recorded inputs are emptied again because they do
-- not name the function that built the text. The next start of a worker with an embedder then
-- embeds the affected issues again with the values in their text.

create or replace function public.issue_embedding_text(title text, spec text) returns text
language sql immutable parallel safe as $$
  select case when spec is null or spec !~ '[^[:space:]]' then title else title || E'\n\n' || spec end
$$;

delete from public.embedding_issue_sources;
