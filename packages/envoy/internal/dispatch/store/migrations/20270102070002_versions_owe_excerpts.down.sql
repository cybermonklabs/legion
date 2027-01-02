set local lock_timeout = '3s';

drop trigger artifact_versions_owe_excerpts on public.artifact_versions;
drop function public.artifact_versions_owe_excerpts();
