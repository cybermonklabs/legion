-- The scratch daemon can finish or delete these rows before the judge reads its receipts.
begin;
create table a2_rig_activity (issue text not null, effect text not null, attempt_role text);

create function a2_rig_watch() returns trigger language plpgsql as $$
declare
  issue_key text;
  effect_kind text;
  started_role text;
begin
  case tg_table_name
    when 'session_attempts' then
      issue_key := new.issue_key;
      effect_kind := 'engine-attempt';
      started_role := new.role;
    when 'outbox' then
      issue_key := new.issue;
      effect_kind := case
        when new.kind = 'notice' and new.payload->>'kind' = 'catch-up' and new.payload->>'role' = 'architect'
          and new.payload->'catch_up'->'launch' = '1'::jsonb and new.payload->'catch_up'->>'relaunch' is null
          and new.payload->>'resend_of' is null then null
        when new.kind in ('notice', 'controller_notice') then concat_ws(':', new.kind, new.payload->>'kind')
        when new.kind = 'supervise' and new.payload->>'op' = 'start' and new.payload->>'role' <> 'architect' then 'legacy-start'
        when new.kind in ('issue_bundle', 'issue_release') or
          (new.kind = 'supervise' and new.payload->>'op' = 'release') then 'idle-release'
        when new.kind in ('close_read', 'close_wait_publish') or
          (new.kind = 'dispatch_status' and new.payload->>'status' = 'done') then 'legacy-close'
        when new.kind in ('gate_seed', 'pending_basis_seed') then 'design-gate'
      end;
    when 'pending_task_deliveries' then
      select c.issue into issue_key from claims c where c.token = new.claim_token and c.role <> 'architect';
      effect_kind := 'pending-task';
    when 'issue_plans' then
      issue_key := new.issue;
      if new.source = 'default' then effect_kind := 'default-plan'; end if;
    when 'design_gates' then
      issue_key := new.issue;
      effect_kind := 'design-gate';
    when 'claims' then
      issue_key := new.issue;
      if new.activity_next_reminder_at is not null then effect_kind := 'phase-reminder'; end if;
  end case;
  if issue_key is not null and effect_kind is not null then
    insert into a2_rig_activity values (issue_key, effect_kind, started_role);
  end if;
  return new;
end;
$$;

create trigger a2_rig_watch after insert on session_attempts for each row execute function a2_rig_watch();
create trigger a2_rig_watch after insert or update of kind, payload on outbox for each row execute function a2_rig_watch();
create trigger a2_rig_watch after insert or update of delivery_id on pending_task_deliveries for each row execute function a2_rig_watch();
create trigger a2_rig_watch after insert or update of source on issue_plans for each row execute function a2_rig_watch();
create trigger a2_rig_watch after insert on design_gates for each row execute function a2_rig_watch();
create trigger a2_rig_watch after update of activity_next_reminder_at on claims for each row execute function a2_rig_watch();
commit;
