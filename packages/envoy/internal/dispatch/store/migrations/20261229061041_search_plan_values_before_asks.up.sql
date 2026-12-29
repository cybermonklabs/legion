-- Search cuts the values of plan bindings before it removes ask blocks. An ask block runs to the
-- next `:::`, so a `:::ask{` in prose, code or a quote ran up to a plan task's opener and took its
-- colons, and the cut then no longer saw the task. The function changes no stored row: a row keeps
-- its text and vector until its next write or a rebuild. The way back is an image rollback alone.
create or replace function public.search_document_text(markdown text) returns text
language sql immutable parallel safe strict as $$
  select public.search_text(regexp_replace(public.search_without_plan_bindings(markdown), '(?s):::ask\{.*?:::', '', 'g'))
$$;
