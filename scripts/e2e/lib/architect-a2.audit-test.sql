\set ON_ERROR_STOP on
select 'a2_audit_' || pg_backend_pid() as schema \gset
create schema :schema;
set search_path to :schema;
create table claims (token text primary key, issue text, role text, request_id uuid, run_epoch bigint);
create table claim_launches (
  claim text, generation bigint, receipt_at timestamptz, primary key (claim, generation));
\ir architect-a2-audit.sql

insert into claims values
  ('legion-rig-rig-1-implementer', 'RIG-1', 'implementer', null, null),
  ('req-a', 'RIG-1', 'implementer', '11111111-1111-4111-8111-111111111111', 1),
  ('req-b', 'RIG-1', 'tester', '22222222-2222-4222-8222-222222222222', 1),
  ('req-c', 'RIG-2', 'merger', '33333333-3333-4333-8333-333333333333', 2);
insert into claim_launches values ('legion-rig-rig-1-implementer', 1, null);
update claim_launches set receipt_at = now() where claim = 'legion-rig-rig-1-implementer';
insert into claim_launches values ('req-a', 1, null);
update claim_launches set receipt_at = now() where claim = 'req-a' and generation = 1;
update claim_launches set receipt_at = now() where claim = 'req-a' and generation = 1;
insert into claim_launches values ('req-b', 1, now());
insert into claim_launches values ('req-a', 2, null);
insert into claim_launches values ('req-c', 1, null);
delete from claim_launches;

do $$
declare
  observed text;
begin
  select string_agg(format('%s %s %s %s %s', issue, role, attempt, run_epoch, state), '; ' order by seq)
    into observed from a2_rig_attempt_states;
  if observed is distinct from
    'RIG-1 implementer req-a:1 1 starting; RIG-1 implementer req-a:1 1 running; RIG-1 tester req-b:1 1 running; ' ||
    'RIG-1 implementer req-a:2 1 starting; RIG-2 merger req-c:1 2 starting' then
    raise exception 'wrong attempt audit: %', observed;
  end if;
  if exists (select from a2_rig_attempt_states
    where request_id is distinct from '11111111-1111-4111-8111-111111111111' and attempt like 'req-a:%') then
    raise exception 'the audit recorded req-a under another request';
  end if;
end $$;
reset search_path;
drop schema :schema cascade;
