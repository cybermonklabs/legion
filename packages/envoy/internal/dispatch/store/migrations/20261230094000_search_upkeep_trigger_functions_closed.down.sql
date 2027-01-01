-- Run it only after the down file of each later migration that turns a trigger function over to its owner: PUBLIC gets
-- EXECUTE back here, and any role that has a table could then run code with the owner's rights through such a function.
-- The file refuses, and changes nothing, while one of these functions runs as its owner.
grant execute on function public.search_upkeep_artifact_versions_mark() to public;
grant execute on function public.search_upkeep_artifacts_mark() to public;
grant execute on function public.search_upkeep_count_rows() to public;
grant execute on function public.search_upkeep_embedding_rows() to public;
grant execute on function public.search_upkeep_issues_mark() to public;
grant execute on function public.search_upkeep_off() to public;
grant execute on function public.search_upkeep_preserve_truncated_markdown() to public;
grant execute on function public.search_upkeep_queue_truncate_refused() to public;
grant execute on function public.search_upkeep_truncated() to public;

do $owners$
declare
  open_owner_functions text;
begin
  select string_agg(p.proname, ', ' order by p.proname)
    into open_owner_functions
    from pg_catalog.pg_proc p
   where p.pronamespace = 'public'::regnamespace and p.prorettype = 'trigger'::regtype and p.prosecdef
     and exists (select from pg_catalog.aclexplode(coalesce(p.proacl, pg_catalog.acldefault('f', p.proowner))) held
       where held.grantee = 0 and held.privilege_type = 'EXECUTE');
  if open_owner_functions is not null then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('PUBLIC would get EXECUTE on functions that run as their owner: %s; run the down files of the later migrations first', open_owner_functions);
  end if;
end
$owners$;

delete from public.schema_migrations where version = 20261230094000;
