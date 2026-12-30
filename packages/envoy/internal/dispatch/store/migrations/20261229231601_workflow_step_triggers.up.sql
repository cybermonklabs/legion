set local lock_timeout = '500ms';
lock table "public"."workflow_step_order"
  in share row exclusive mode nowait;
create or replace trigger zz_row_security_stamp before insert or update of "issue", "project_key" on public.workflow_step_order for each row execute function public.workflow_step_order_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_step_order for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.workflow_step_order_row_security_stamp();
