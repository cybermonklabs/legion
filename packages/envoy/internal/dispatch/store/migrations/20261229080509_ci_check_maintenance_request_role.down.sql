-- PUBLIC gets no trigger function back: 20261229060000_check_scope_trigger_owners took that right from each of them, so that
-- no other login can have its own table run one.
alter function public.check_states_owe_ci_attesters(text[]) security invoker;
alter function public.check_states_owe_ci_attesters(text[]) reset search_path;
grant execute on function public.check_states_owe_ci_attesters(text[]) to public;
do $$
begin
    if not exists (select from public.schema_migrations where version = 20261225191957) then
        alter function public.merge_window_workflow_rows() security invoker;
        alter function public.merge_window_workflow_rows() reset search_path;
    end if;
end
$$;
alter function public.check_states_owe_ci_role_holders() security invoker;
alter function public.check_states_owe_ci_role_holders() reset search_path;
