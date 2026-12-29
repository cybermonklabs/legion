-- Retain the original provider identity verified when a plan binds an explicit pull request.
alter table workflow_task_pull_requests
    add column original_repository_id bigint,
    add column original_pull_request_id bigint;

do $$
begin
    if exists (select 1 from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (original_repository_id, original_pull_request_id)
            on public.workflow_task_pull_requests to dispatch_reader;
    end if;
end
$$;
