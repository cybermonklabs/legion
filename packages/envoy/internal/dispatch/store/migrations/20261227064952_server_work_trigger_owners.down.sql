alter function public.record_project_made_private() security invoker;
alter function public.record_project_made_private() reset search_path;
grant execute on function public.record_project_made_private() to public;
alter function public.projects_session_projects_swept() security invoker;
alter function public.projects_session_projects_swept() reset search_path;
grant execute on function public.projects_session_projects_swept() to public;
alter function public.check_states_owe_head() security invoker;
alter function public.check_states_owe_head() reset search_path;
grant execute on function public.check_states_owe_head() to public;
alter function public.check_states_owe_pull_request(text, integer) security invoker;
alter function public.check_states_owe_pull_request(text, integer) reset search_path;
grant execute on function public.check_states_owe_pull_request(text, integer) to public;
alter function public.meaning_vectors_embedding_delete_stmt() security invoker;
alter function public.meaning_vectors_embedding_delete_stmt() reset search_path;
grant execute on function public.meaning_vectors_embedding_delete_stmt() to public;

grant select, insert, update, delete on public.comment_list_mark_sources, public.comment_list_mark_scopes to dispatch_app;
