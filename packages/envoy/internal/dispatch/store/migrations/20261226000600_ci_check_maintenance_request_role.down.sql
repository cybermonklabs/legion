alter function public.check_states_owe_ci_attesters(text[]) security invoker;
alter function public.check_states_owe_ci_attesters(text[]) reset search_path;
grant execute on function public.check_states_owe_ci_attesters(text[]) to public;
do $$
begin
    -- 20261225191959 makes this function run as its owner and has no down file, so where it stands the function stays so.
    if not exists (select from public.schema_migrations where version = 20261225191959) then
        alter function public.merge_window_workflow_rows() security invoker;
        alter function public.merge_window_workflow_rows() reset search_path;
        grant execute on function public.merge_window_workflow_rows() to public;
    end if;
end
$$;
alter function public.check_states_owe_ci_role_holders() security invoker;
alter function public.check_states_owe_ci_role_holders() reset search_path;
grant execute on function public.check_states_owe_ci_role_holders() to public;
