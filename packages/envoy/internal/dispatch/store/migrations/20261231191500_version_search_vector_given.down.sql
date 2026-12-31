-- Puts back artifact_versions_search as 20261222010749 made it. Run it at any time: an insert that gives a vector has it
-- made again from the text.
create or replace function public.artifact_versions_search() returns trigger language plpgsql as $$
begin
  if tg_op = 'UPDATE' and new.markdown is null and old.markdown is not null then
    new.search := old.search;
    return new;
  end if;
  new.search := search_vector('', search_document_text(new.markdown));
  return new;
end $$;
revoke all on function public.artifact_versions_search() from public;
