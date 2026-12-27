-- 20261227064952_server_work_trigger_owners.up.sql - triggers that keep server-only tables run as their owner.
--
-- check_states_owe keeps the caller's rights, so a request cannot owe work by calling it.
-- PostgreSQL checks the right to insert even where an insert finds no row, so every delete of an
-- embedded row needs the owner's rights in meaning_vectors_embedding_delete_stmt.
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

revoke select, insert, update, delete on public.comment_list_mark_sources, public.comment_list_mark_scopes from dispatch_app;
