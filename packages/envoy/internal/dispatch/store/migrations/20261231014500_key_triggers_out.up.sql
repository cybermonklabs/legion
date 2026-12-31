-- No trigger writes the keys of rows any more: each save paid for them, and no server reads a row by its keys. The columns, the
-- functions and the paused key fill stay.
--
-- Only a database that ran the first texts of 20261229080211 to 20261229080306 has such triggers. The others lock no table here.
set local lock_timeout = '500ms';
do $$
declare
  held record;
  relations text;
begin
  select string_agg(distinct format('%I.%I', space.nspname, relation.relname), ', ') into relations
    from pg_catalog.pg_trigger installed
    join pg_catalog.pg_class relation on relation.oid = installed.tgrelid
    join pg_catalog.pg_namespace space on space.oid = relation.relnamespace
    where space.nspname = 'public' and installed.tgname like 'zz\_row\_security\_%' and installed.tgparentid = 0;
  if relations is null then
    return;
  end if;
  execute 'lock table ' || relations || ' in access exclusive mode nowait';
  for held in
    select installed.tgname as name, relation.relname as relation
      from pg_catalog.pg_trigger installed
      join pg_catalog.pg_class relation on relation.oid = installed.tgrelid
      where relation.relnamespace = 'public'::regnamespace and installed.tgname like 'zz\_row\_security\_%' and installed.tgparentid = 0
  loop
    execute format('drop trigger %I on public.%I', held.name, held.relation);
  end loop;
end
$$;
