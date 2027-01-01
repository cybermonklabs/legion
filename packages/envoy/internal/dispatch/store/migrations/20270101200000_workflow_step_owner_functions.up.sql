-- The functions that keep workflow_step_order run as its owner. So a write of a step keeps the step's row also where its
-- writer may not read a row that it is made from, and no request needs a right to write the table. Every server writes the
-- table through these functions alone, also one of the release before. They keep their text and their search_path.
--
-- It comes before the policies of the table, because a request's write of a step runs these functions.
-- workflow_step_writer_projects(jsonb) and unfilled_step_writer_projects(text) stay open, because a request's statements
-- call them.
--
-- Locks: none that a read or a write of a table waits for.
revoke execute on function public.workflow_sync_step(text) from public;

alter function public.workflow_sync_step(text) security definer;
alter function public.workflow_sync_step_node() security definer;
alter function public.workflow_sync_step_link() security definer;
alter function public.workflow_truncate_step_order() security definer;

revoke insert, update, delete on public.workflow_step_order from dispatch_app;
