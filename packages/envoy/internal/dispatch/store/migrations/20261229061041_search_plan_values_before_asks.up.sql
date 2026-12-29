-- Search cuts the values of plan bindings before it removes ask blocks, and it cuts them on a
-- plan task written in a footnote. The removal of ask blocks reads from `:::ask{` to the next
-- `:::`, so a `:::ask{` in prose, code or a quote reached a plan task's opener and took its
-- colons, and the cut then no longer saw the task. The cut's line test also read no footnote
-- label, so a task written under one kept its values whatever the order of the two steps.
-- This migration changes no stored row: a row keeps its text and vector until its next write or
-- a rebuild. A rebuild of the rows stored before it runs after it, since an earlier rebuild
-- computes the text in the old order.
-- An image rollback leaves these functions in place. The release before calls
-- search_document_text by name with one text argument, from its queries and through the
-- database's triggers, so it runs with this function unchanged, and its search still omits the
-- values. The way back for the functions themselves is this migration's own .down.sql.
create or replace function public.search_without_plan_bindings(markdown text) returns text
language sql immutable parallel safe strict as $function$
  select case when strpos(markdown, ':::plan_task{') = 0 then markdown else (
    select string_agg(case
      when line ~ $opener$^[[:blank:]>]*(?:(?:[-+*]|[0-9]{1,9}[.)]|\[\^(?:[^]\\]|\\.)+\]:)[[:blank:]>]+)*:{3,}plan_task[{].*[}][[:blank:]\r]*$$opener$
      then regexp_replace(line, $attribute$([[:blank:]{])(?:needs|issue)[[:blank:]]*=[[:blank:]]*"[^"]*"|("[^"]*")$attribute$, '\1\2', 'g')
      else line end, chr(10) order by position)
    from string_to_table(markdown, chr(10)) with ordinality as lines(line, position)
  ) end
$function$;

create or replace function public.search_document_text(markdown text) returns text
language sql immutable parallel safe strict as $$
  select public.search_text(regexp_replace(public.search_without_plan_bindings(markdown), '(?s):::ask\{.*?:::', '', 'g'))
$$;
