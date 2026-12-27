-- A partition without the up file's comment was closed by its maker, so it stays closed.
do $partitions$
declare
  part record;
  rights text;
begin
  for part in
    select c.oid::regclass as name,
           pg_catalog.obj_description(p.oid, 'pg_policy')::jsonb -> 'text_tree_partition_access' as before
      from pg_catalog.pg_policy p join pg_catalog.pg_class c on c.oid = p.polrelid
     where c.relnamespace = 'public'::regnamespace and p.polname = 'dispatch_row_security'
       and starts_with(pg_catalog.obj_description(p.oid, 'pg_policy'), '{"text_tree_partition_access"')
     order by c.relname
  loop
    if (part.before ->> 'closed')::boolean then
      execute format('comment on policy dispatch_row_security on %s is %L', part.name, part.before ->> 'comment');
    else
      execute format('drop policy dispatch_row_security on %s', part.name);
    end if;
    if not (part.before ->> 'others')::boolean then
      execute format('drop policy dispatch_other_roles on %s', part.name);
    end if;
    if not (part.before ->> 'secured')::boolean then
      execute format('alter table only %s disable row level security', part.name);
    end if;
    select string_agg(held, ', ') into rights from jsonb_array_elements_text(part.before -> 'rights') held;
    if rights is not null then
      execute format('grant %s on %s to dispatch_app', rights, part.name);
    end if;
  end loop;
end
$partitions$;
