-- c-page accept diagnostic (iii), a scratch commit of the head that never merges: drops every
-- trigger of the issue backlink count's marks, so a save fires none of the mark functions.
create table public.diagnostic_accept_mark_functions as
select distinct p.oid as function_oid, p.oid::regprocedure::text as signature,
       pg_catalog.md5(pg_catalog.pg_get_functiondef(p.oid)) as definition_md5
from pg_catalog.pg_trigger t
join pg_catalog.pg_proc p on p.oid = t.tgfoid
where t.tgname like 'issue_backlink_mark%' and not t.tgisinternal;

create table public.diagnostic_accept_mark_triggers as
select t.tgname, t.tgrelid::regclass::text as relation, t.tgfoid as function_oid
from pg_catalog.pg_trigger t
where t.tgname like 'issue_backlink_mark%' and not t.tgisinternal;

do $$
declare
  t record;
begin
  if (select count(*) from public.diagnostic_accept_mark_functions) <> 15
     or (select count(*) from public.diagnostic_accept_mark_triggers) <> 56 then
    raise exception 'the diagnostic requires the head''s 15 functions and 56 triggers before their drop';
  end if;
  for t in select tgname, tgrelid::regclass as relation from pg_catalog.pg_trigger
           where tgname like 'issue_backlink_mark%' and not tgisinternal loop
    execute pg_catalog.format('drop trigger %I on %s', t.tgname, t.relation);
  end loop;
end $$;
