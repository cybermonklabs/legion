\set ON_ERROR_STOP on
select 'a2_audit_' || pg_backend_pid() as schema \gset
create schema :schema;
set search_path to :schema;
create table session_attempts (issue_key text, role text);
create table outbox (issue text, kind text, payload jsonb);
create table claims (token text, role text, issue text, activity_next_reminder_at timestamptz);
create table pending_task_deliveries (claim_token text, delivery_id text);
create table issue_plans (issue text, source text);
create table design_gates (issue text);
\ir architect-a2-audit.sql

insert into session_attempts values ('RIG-1', 'architect'), ('RIG-1', 'implementer'), ('RIG-1', 'retro'), ('RIG-1', 'merger');
insert into outbox values
  ('RIG-1', 'notice', '{"kind":"engine-attempt"}'),
  ('RIG-1', 'controller_notice', '{"kind":"engine-attempt"}'),
  ('RIG-1', 'notice', '{}'),
  ('RIG-1', 'controller_notice', '{}'),
  ('RIG-1', 'notice', '{"kind":"catch-up","role":"architect"}'),
  ('RIG-1', 'notice', '{"kind":"catch-up","role":"architect","catch_up":{"generation":1,"launch":2}}'),
  ('RIG-1', 'controller_notice', '{"kind":"catch-up","role":"architect","catch_up":{"generation":1,"launch":1}}'),
  ('RIG-2', 'notice', '{"kind":"catch-up","role":"architect","catch_up":{"generation":1,"launch":1}}');
delete from outbox;

do $$
declare
  attempts text[];
  legacy text[];
  clean bigint;
begin
  select array_agg(attempt_role order by attempt_role) filter (where effect = 'engine-attempt'),
         array_agg(effect order by effect) filter (where effect <> 'engine-attempt')
    into attempts, legacy from a2_rig_activity where issue = 'RIG-1';
  if attempts is distinct from array['architect', 'implementer', 'merger', 'retro'] or
     legacy is distinct from array['controller_notice', 'controller_notice:catch-up', 'controller_notice:engine-attempt',
                                    'notice', 'notice:catch-up', 'notice:catch-up', 'notice:engine-attempt'] then
    raise exception 'wrong audit after deleting outbox rows: attempts %, legacy %', attempts, legacy;
  end if;
  select count(*) into clean from a2_rig_activity where issue = 'RIG-2';
  if clean <> 0 then
    raise exception 'architect startup catch-up entered the audit';
  end if;
end $$;
reset search_path;
drop schema :schema cascade;
