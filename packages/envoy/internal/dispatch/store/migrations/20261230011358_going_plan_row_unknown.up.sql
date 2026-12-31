-- A row whose call was sent to a route that keeps no answer under a request key is unknown until
-- its landing is kept, so a crash in between never sends the call again.
alter table going_plan_rows drop constraint going_plan_rows_state_check;
alter table going_plan_rows add constraint going_plan_rows_state_check
  check (state in ('waiting', 'approved', 'done', 'failed', 'skipped', 'unknown')) not valid;
