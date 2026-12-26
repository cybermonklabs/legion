set local lock_timeout = '500ms';

drop trigger issues_never_appended_insert on public.issues;
drop trigger issues_never_appended_update on public.issues;
drop trigger issues_never_appended_delete on public.issues;
drop trigger issues_never_appended_truncate on public.issues;
drop function public.issues_never_appended_write();
drop function public.issues_never_appended_truncate();
drop table public.issues_never_appended;
delete from public.schema_migrations where version = 20261224163837;
