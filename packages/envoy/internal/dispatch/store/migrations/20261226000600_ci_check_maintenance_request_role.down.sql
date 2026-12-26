alter function public.check_states_owe_ci_attesters(text[]) security invoker;
alter function public.check_states_owe_ci_attesters(text[]) reset search_path;
grant execute on function public.check_states_owe_ci_attesters(text[]) to public;
alter function public.merge_window_workflow_rows() security invoker;
alter function public.merge_window_workflow_rows() reset search_path;
grant execute on function public.merge_window_workflow_rows() to public;
alter function public.check_states_owe_ci_role_holders() security invoker;
alter function public.check_states_owe_ci_role_holders() reset search_path;
grant execute on function public.check_states_owe_ci_role_holders() to public;
