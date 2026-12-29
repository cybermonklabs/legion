-- Run it only after the down file of each later migration that turns a trigger function over to its owner: PUBLIC gets
-- EXECUTE back here, and any role that has a table could then run code with the owner's rights through such a function.
--
-- None of the twelve functions had a setting of its own before the up file.
alter function public.check_scope_owe_applicability() security invoker reset search_path;
alter function public.check_scope_owe_document_version() security invoker reset search_path;
alter function public.check_scope_owe_former_head() security invoker reset search_path;
alter function public.check_scope_owe_head() security invoker reset search_path;
alter function public.check_scope_owe_link() security invoker reset search_path;
alter function public.check_scope_owe_window_repository() security invoker reset search_path;
alter function public.check_states_owe_issue_tree() security invoker reset search_path;
alter function public.check_states_owe_merge_basis() security invoker reset search_path;
alter function public.check_states_owe_project() security invoker reset search_path;
alter function public.check_states_owe_project_approval_requirement() security invoker reset search_path;
alter function public.check_states_owe_reparented_approval() security invoker reset search_path;
alter function public.check_states_owe_verification_approval() security invoker reset search_path;

-- A function without the up file's comment gets nothing: PUBLIC could not execute it before, or a later migration made it.
do $bindings$
declare
  marked record;
begin
  for marked in
    select p.oid::regprocedure as name,
           pg_catalog.obj_description(p.oid, 'pg_proc')::jsonb -> 'public_execute_before_20261229060000' as before
      from pg_catalog.pg_proc p
     where p.pronamespace = 'public'::regnamespace
       and starts_with(pg_catalog.obj_description(p.oid, 'pg_proc'), '{"public_execute_before_20261229060000"')
     order by p.proname
  loop
    execute format('grant execute on function %s to public', marked.name);
    execute format('comment on function %s is %L', marked.name, marked.before ->> 'comment');
  end loop;
end
$bindings$;

delete from public.schema_migrations where version = 20261229060000;
