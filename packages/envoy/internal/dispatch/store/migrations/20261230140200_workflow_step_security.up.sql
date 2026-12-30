-- The stamp gives each row that is stored without its project the project of its issue. The key fill of the table gives the
-- rows that are stored already theirs.
set local lock_timeout = '500ms';
create or replace function public.workflow_step_order_row_security_stamp()
