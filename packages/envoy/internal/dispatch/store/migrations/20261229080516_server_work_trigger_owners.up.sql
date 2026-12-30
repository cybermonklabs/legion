-- 20261229080516_server_work_trigger_owners.up.sql - triggers that keep server-only tables run as their owner.
--
-- check_states_owe keeps the caller's rights, so a request cannot owe work by calling it.
-- PostgreSQL checks the right to insert even where an insert finds no row, so every delete of an
-- embedded row needs the owner's rights in meaning_vectors_embedding_delete_stmt.
-- check_states_owe_former_head and ci_check_map_heads_owe call check_states_owe_pull_request, which no writer may call.
-- legion_fence_activation looks for the fence of any project, and issue_role_holders_revise keeps the count of an issue's
-- holders for every reader.
alter function public.record_project_made_private() security definer;
alter function public.record_project_made_private() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.record_project_made_private() from public;
alter function public.projects_session_projects_swept() security definer;
alter function public.projects_session_projects_swept() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.projects_session_projects_swept() from public;
alter function public.check_states_owe_head() security definer;
alter function public.check_states_owe_head() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_head() from public;
alter function public.check_states_owe_pull_request(text, integer) security definer;
alter function public.check_states_owe_pull_request(text, integer) set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_pull_request(text, integer) from public;
alter function public.meaning_vectors_embedding_delete_stmt() security definer;
alter function public.meaning_vectors_embedding_delete_stmt() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.meaning_vectors_embedding_delete_stmt() from public;
alter function public.issue_role_holders_revise() security definer;
alter function public.issue_role_holders_revise() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.issue_role_holders_revise() from public;
alter function public.legion_fence_activation() security definer;
alter function public.legion_fence_activation() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.legion_fence_activation() from public;
alter function public.check_states_owe_former_head() security definer;
alter function public.check_states_owe_former_head() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_former_head() from public;
alter function public.ci_check_map_heads_owe() security definer;
alter function public.ci_check_map_heads_owe() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.ci_check_map_heads_owe() from public;
