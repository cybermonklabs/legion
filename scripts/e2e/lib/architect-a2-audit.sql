begin;
create table a2_rig_attempt_states (
  seq bigint generated always as identity primary key,
  issue text not null,
  role text not null,
  request_id uuid not null,
  run_epoch bigint,
  attempt text not null,
  state text not null check (state in ('starting', 'running')),
  at timestamptz not null default clock_timestamp());

create function a2_rig_attempt_state() returns trigger language plpgsql as $$
declare
  audited_issue text;
  audited_role text;
  audited_request uuid;
  audited_epoch bigint;
begin
  if tg_op = 'UPDATE' and (old.receipt_at is not null or new.receipt_at is null) then
    return new;
  end if;
  select c.issue, c.role, c.request_id, c.run_epoch
    into audited_issue, audited_role, audited_request, audited_epoch
    from claims c where c.token = new.claim and c.request_id is not null;
  if found then
    insert into a2_rig_attempt_states (issue, role, request_id, run_epoch, attempt, state)
      values (audited_issue, audited_role, audited_request, audited_epoch, new.claim || ':' || new.generation,
        case when new.receipt_at is null then 'starting' else 'running' end);
  end if;
  return new;
end;
$$;

create trigger a2_rig_attempt_state after insert or update of receipt_at on claim_launches
  for each row execute function a2_rig_attempt_state();
commit;
