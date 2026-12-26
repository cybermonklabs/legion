set local lock_timeout = '500ms';

drop trigger issues_key_has_project_prefix on public.issues;
drop function public.issues_key_has_project_prefix();
delete from public.schema_migrations where version = 20261225135946;
