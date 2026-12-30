-- Run it only after the down file of 20261230112931_search_upkeep_function_owners: PUBLIC gets EXECUTE back here, and any
-- role could then run code with the owner's rights through such a function. The file refuses, and changes nothing, while
-- one of these functions runs as its owner. search_upkeep_emit_issue_text is the exception, because another migration can
-- give it its owner's rights: where it has them, the file goes on and leaves that function closed.
revoke execute on function public.embedding_windows_enqueue(text, text, jsonb) from dispatch_app;
revoke execute on function public.search_upkeep_issue_classes(text[]) from dispatch_app;
revoke execute on function public.search_upkeep_kept_triggers_stand() from dispatch_app;
revoke execute on function public.search_upkeep_slot(text, text) from dispatch_app;
revoke execute on function public.search_upkeep_touch_slots(int[]) from dispatch_app;

grant execute on function public.embedding_windows_enqueue(text, text, jsonb) to public;
grant execute on function public.search_upkeep_artifact_versions_mark() to public;
grant execute on function public.search_upkeep_artifacts_mark() to public;
grant execute on function public.search_upkeep_count_rows() to public;
grant execute on function public.search_upkeep_embedding_rows() to public;
grant execute on function public.search_upkeep_emit_count(text, bigint) to public;
grant execute on function public.search_upkeep_issue_classes(text[]) to public;
grant execute on function public.search_upkeep_issues_mark() to public;
grant execute on function public.search_upkeep_kept_triggers_stand() to public;
grant execute on function public.search_upkeep_off() to public;
grant execute on function public.search_upkeep_preserve_truncated_markdown() to public;
grant execute on function public.search_upkeep_queue_truncate_refused() to public;
grant execute on function public.search_upkeep_slot(text, text) to public;
grant execute on function public.search_upkeep_touch_issues(text[]) to public;
grant execute on function public.search_upkeep_touch_slots(int[]) to public;
grant execute on function public.search_upkeep_truncated() to public;

do $rights$
declare
  open_owner_functions text;
begin
  if not (select prosecdef from pg_catalog.pg_proc where oid = 'public.search_upkeep_emit_issue_text(text[])'::regprocedure) then
    grant execute on function public.search_upkeep_emit_issue_text(text[]) to public;
  end if;

  select string_agg(p.proname, ', ' order by p.proname)
    into open_owner_functions
    from pg_catalog.pg_proc p
   where p.pronamespace = 'public'::regnamespace and p.proname ~ '^(search_upkeep|embedding_windows)_' and p.prosecdef
     and exists (select from pg_catalog.aclexplode(coalesce(p.proacl, pg_catalog.acldefault('f', p.proowner))) held
       where held.grantee = 0 and held.privilege_type = 'EXECUTE');
  if open_owner_functions is not null then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('PUBLIC would get EXECUTE on functions that run as their owner: %s; run the down file of 20261230112931_search_upkeep_function_owners first', open_owner_functions);
  end if;
end
$rights$;

delete from public.schema_migrations where version = 20261230112930;
