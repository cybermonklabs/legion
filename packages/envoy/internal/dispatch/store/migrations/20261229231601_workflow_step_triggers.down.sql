set local lock_timeout = '500ms';
drop trigger zz_row_security_stamp_unfilled on public.workflow_step_order;
drop trigger zz_row_security_stamp on public.workflow_step_order;
