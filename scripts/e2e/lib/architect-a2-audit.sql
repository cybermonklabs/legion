-- The scratch daemon can finish or delete these rows before the judge reads its receipts.
begin;
create table a2_rig_activity (issue text not null, effect text not null, attempt_role text);
create table a2_rig_architect_first_ready (issue text primary key, launch_generation bigint not null, catch_up_row bigint);

create function a2_rig_watch() returns trigger language plpgsql as $$
declare
  audited_issue text;
  effect_kind text;
  started_role text;
begin
  case tg_table_name
    when 'session_attempts' then
      audited_issue := new.issue_key;
      effect_kind := 'engine-attempt';
      started_role := new.role;
    when 'claim_launches' then
      select c.issue into audited_issue from claims c where c.token = new.claim and c.role = 'architect';
      if audited_issue is not null then
        if exists (select from session_attempts a
          where a.issue_key = audited_issue and a.role = 'architect' and a.claim_token = new.claim
            and a.launch_generation = new.generation and a.state <> 'wanted') then
          effect_kind := 'engine-architect-start';
        else
          effect_kind := 'legacy-start';
        end if;
      end if;
    when 'outbox' then
      audited_issue := new.issue;
      if new.kind = 'notice' and new.payload->>'kind' = 'catch-up' and new.payload->>'role' = 'architect'
        and new.payload->'catch_up'->>'relaunch' is null and new.payload->>'resend_of' is null
        and new.payload->>'paced_at' is null then
        update a2_rig_architect_first_ready
          set catch_up_row = new.id
          where issue = audited_issue and new.payload->'catch_up'->'launch' = to_jsonb(launch_generation)
            and (catch_up_row is null or catch_up_row = new.id);
        if found then return new; end if;
      end if;
      effect_kind := case
        when new.kind in ('notice', 'controller_notice') then concat_ws(':', new.kind, new.payload->>'kind')
        when new.kind = 'supervise' and new.payload->>'op' = 'start' and new.payload->>'role' <> 'architect' then 'legacy-start'
        when new.kind in ('issue_bundle', 'issue_release') or
          (new.kind = 'supervise' and new.payload->>'op' = 'release') then 'idle-release'
        when new.kind in ('close_read', 'close_wait_publish') or
          (new.kind = 'dispatch_status' and new.payload->>'status' = 'done') then 'legacy-close'
        when new.kind in ('gate_seed', 'pending_basis_seed') then 'design-gate'
      end;
    when 'pending_task_deliveries' then
      select c.issue into audited_issue from claims c where c.token = new.claim_token;
      effect_kind := 'pending-task';
    when 'issue_plans' then
      audited_issue := new.issue;
      if new.source = 'default' then effect_kind := 'default-plan'; end if;
    when 'design_gates' then
      audited_issue := new.issue;
      effect_kind := 'design-gate';
    when 'claims' then
      audited_issue := new.issue;
      if new.role = 'architect' and new.state = 'ready' and new.last_ready is not null and new.generation > 0 then
        insert into a2_rig_architect_first_ready (issue, launch_generation) values (new.issue, new.generation)
          on conflict do nothing;
      end if;
      if new.activity_next_reminder_at is not null then effect_kind := 'phase-reminder'; end if;
  end case;
  if audited_issue is not null and effect_kind is not null then
    insert into a2_rig_activity values (audited_issue, effect_kind, started_role);
  end if;
  return new;
end;
$$;

create trigger a2_rig_watch after insert on session_attempts for each row execute function a2_rig_watch();
create trigger a2_rig_watch after insert on claim_launches for each row execute function a2_rig_watch();
create trigger a2_rig_watch after insert or update of kind, payload on outbox for each row execute function a2_rig_watch();
create trigger a2_rig_watch after insert or update of delivery_id on pending_task_deliveries for each row execute function a2_rig_watch();
create trigger a2_rig_watch after insert or update of source on issue_plans for each row execute function a2_rig_watch();
create trigger a2_rig_watch after insert on design_gates for each row execute function a2_rig_watch();
create trigger a2_rig_watch after insert or update of state, last_ready, activity_next_reminder_at on claims
  for each row execute function a2_rig_watch();
commit;
