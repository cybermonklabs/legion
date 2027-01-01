create or replace function public.artifact_versions_search() returns trigger
language plpgsql as $$
begin
  if tg_op = 'UPDATE' and new.markdown is null and old.markdown is not null then
    new.search := old.search;
    return new;
  end if;
  new.search := public.document_version_words(new.markdown);
  return new;
end $$;

alter function public.document_version_words_may_wait() parallel unsafe;
