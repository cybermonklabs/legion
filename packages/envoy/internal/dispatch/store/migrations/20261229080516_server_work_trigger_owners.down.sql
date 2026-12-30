-- PUBLIC gets back no trigger function that 20261229060000_trigger_functions_closed had taken from it, so that no other
-- login can have its own table run one.
alter function public.record_project_made_private() security invoker;
alter function public.record_project_made_private() reset search_path;
alter function public.projects_session_projects_swept() security invoker;
alter function public.projects_session_projects_swept() reset search_path;
alter function public.check_states_owe_head() security invoker;
alter function public.check_states_owe_head() reset search_path;
alter function public.check_states_owe_pull_request(text, integer) security invoker;
alter function public.check_states_owe_pull_request(text, integer) reset search_path;
grant execute on function public.check_states_owe_pull_request(text, integer) to public;
alter function public.meaning_vectors_embedding_delete_stmt() security invoker;
alter function public.meaning_vectors_embedding_delete_stmt() reset search_path;
alter function public.issue_role_holders_revise() security invoker;
alter function public.issue_role_holders_revise() reset search_path;
grant execute on function public.issue_role_holders_revise() to public;
alter function public.legion_fence_activation() security invoker;
alter function public.legion_fence_activation() reset search_path;
grant execute on function public.legion_fence_activation() to public;
alter function public.check_states_owe_former_head() security invoker;
alter function public.check_states_owe_former_head() reset search_path;
alter function public.ci_check_map_heads_owe() security invoker;
alter function public.ci_check_map_heads_owe() reset search_path;
