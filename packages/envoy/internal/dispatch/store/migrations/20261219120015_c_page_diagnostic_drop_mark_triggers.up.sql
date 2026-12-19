-- c-page accept diagnostic (iii), a scratch commit of the head that never merges: drops every
-- trigger of the issue backlink count's marks, so a save fires none of the mark functions.
do $$
declare
  t record;
begin
  for t in select tgname, tgrelid::regclass as relation from pg_catalog.pg_trigger
           where tgname like 'issue_backlink_mark%' and not tgisinternal loop
    execute pg_catalog.format('drop trigger %I on %s', t.tgname, t.relation);
  end loop;
end $$;
