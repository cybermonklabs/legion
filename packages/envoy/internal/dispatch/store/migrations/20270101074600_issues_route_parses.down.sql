set local lock_timeout = '500ms';

drop trigger issues_route_parses on public.issues;
drop function public.issues_route_parses();
delete from public.schema_migrations where version = 20270101074600;
