-- Run it after the down file of 20270101200200, whose policies name the column. The fill's row goes with the column, or a
-- later deploy would add the column again and its fill, ended by that row, would pass over every row.
--
-- Locks: ACCESS EXCLUSIVE on workflow_step_order. Run the file again where the wait for it ends.
set local lock_timeout = '500ms';
drop trigger zz_row_security_stamp_unfilled on public.workflow_step_order;
drop trigger zz_row_security_stamp on public.workflow_step_order;
drop function public.workflow_step_order_row_security_stamp();
alter table public.workflow_step_order drop column project_key;
delete from public.key_fills where table_name = 'workflow_step_order';
delete from public.schema_migrations where version = 20270101200100;
