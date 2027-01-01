-- Run it after the down file of 20270101200200: under the policies of that file a request's write of a step fails with its
-- writer's own rights, or leaves the step's row wrong.
grant insert, update, delete on public.workflow_step_order to dispatch_app, dispatch_open;

alter function public.workflow_truncate_step_order() security invoker;
alter function public.workflow_sync_step_link() security invoker;
alter function public.workflow_sync_step_node() security invoker;
alter function public.workflow_sync_step(text) security invoker;

grant execute on function public.workflow_sync_step(text) to public;

delete from public.schema_migrations where version = 20270101200000;
