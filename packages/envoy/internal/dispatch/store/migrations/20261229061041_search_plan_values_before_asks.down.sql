-- Returns search_document_text and search_without_plan_bindings to the texts of
-- 20261225215433, in which the removal of ask blocks runs first and the cut of plan values reads
-- no footnote label. After this, the search text of every row written from then on holds the
-- `needs` and `issue` values of a plan task that follows a `:::ask{` in prose, code or a quote,
-- and of one written in a footnote, and those values can name issues a reader may not see. Run
-- it only to serve a build that needs those texts, and only with
-- `PGOPTIONS='-c statement_timeout=0 -c lock_timeout=5s' psql -v ON_ERROR_STOP=1
-- --single-transaction -f <file>` as the login that runs the server's migrations.
-- It changes no stored row, so the rows written while the newer texts stood keep their text and
-- vector until their next write.
create or replace function public.search_without_plan_bindings(markdown text) returns text
language sql immutable parallel safe strict as $function$
  select case when strpos(markdown, ':::plan_task{') = 0 then markdown else (
    select string_agg(case
      when line ~ $opener$^[[:blank:]>]*(?:(?:[-+*]|[0-9]{1,9}[.)])[[:blank:]>]+)*:{3,}plan_task[{].*[}][[:blank:]\r]*$$opener$
      then regexp_replace(line, $attribute$([[:blank:]{])(?:needs|issue)[[:blank:]]*=[[:blank:]]*"[^"]*"|("[^"]*")$attribute$, '\1\2', 'g')
      else line end, chr(10) order by position)
    from string_to_table(markdown, chr(10)) with ordinality as lines(line, position)
  ) end
$function$;

create or replace function public.search_document_text(markdown text) returns text
language sql immutable parallel safe strict as $$
  select public.search_text(public.search_without_plan_bindings(regexp_replace(markdown, '(?s):::ask\{.*?:::', '', 'g')))
$$;
