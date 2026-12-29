-- Search cuts the values of plan bindings before it removes ask blocks. An ask block runs to the
-- next `:::`, so a `:::ask{` in prose, code or a quote ran up to a plan task's opener and took its
-- colons, and the cut then no longer saw the task. The function changes no stored row: a row keeps
-- its text and vector until its next write or a rebuild.
-- An image rollback leaves this function in place. The release before calls search_document_text
-- by name with one text argument, from its queries and through the database's triggers, so it runs
-- with this function unchanged, and its search still omits the values.
create or replace function public.search_document_text(markdown text) returns text
language sql immutable parallel safe strict as $$
  select public.search_text(regexp_replace(public.search_without_plan_bindings(markdown), '(?s):::ask\{.*?:::', '', 'g'))
$$;
