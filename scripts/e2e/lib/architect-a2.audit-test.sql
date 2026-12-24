\set ON_ERROR_STOP on
select 'a2_audit_' || pg_backend_pid() as schema \gset
create schema :schema;
set search_path to :schema;
create table session_attempts (
  issue_key text, role text, claim_token text, launch_generation bigint, state text, receipt_at timestamptz);
create table outbox (issue text, kind text, payload jsonb, id bigint generated always as identity);
create table claims (
  token text primary key, role text, issue text, activity_next_reminder_at timestamptz,
  generation bigint default 0, state text default 'queued', last_ready timestamptz);
create table claim_launches (claim text, generation bigint, primary key (claim, generation));
create table pending_task_deliveries (claim_token text, delivery_id text);
create table issue_plans (issue text, source text);
create table design_gates (issue text);
\ir architect-a2-audit.sql

insert into session_attempts (issue_key, role) values
  ('RIG-1', 'architect'), ('RIG-1', 'implementer'), ('RIG-1', 'retro'), ('RIG-1', 'merger');
insert into claims (token, role, issue) values
  ('startup-1', 'architect', 'RIG-2'),
  ('startup-2', 'architect', 'RIG-3'),
  ('legacy-1', 'architect', 'RIG-4'),
  ('legacy-2', 'architect', 'RIG-5'),
  ('typed', 'architect', 'RIG-6'),
  ('legacy-worker', 'implementer', 'RIG-7');
update claims set generation = 1, state = 'ready', last_ready = now() where token = 'startup-1';
update claims set generation = 1, state = 'failed' where token = 'startup-2';
update claims set generation = 2, state = 'ready', last_ready = now() where token = 'startup-2';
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

insert into session_attempts (issue_key, role, claim_token, launch_generation, state) values
  ('RIG-5', 'architect', 'legacy-2', 2, 'starting'),
  ('RIG-6', 'architect', 'typed', 3, 'starting'),
  ('RIG-4', 'architect', 'not-launched', 1, 'starting');
insert into claim_launches values ('legacy-1', 1), ('legacy-2', 3), ('typed', 3);
update session_attempts set receipt_at = now(), state = 'running' where claim_token = 'typed';
insert into pending_task_deliveries values ('typed', 'outbox:1'), ('legacy-worker', 'outbox:2');
delete from pending_task_deliveries;
delete from claim_launches;

insert into outbox values
  ('RIG-3', 'notice', '{"kind":"catch-up","role":"architect","catch_up":{"generation":1,"launch":2}}');
update claims set generation = 3, last_ready = now() where token = 'startup-2';
insert into outbox values
  ('RIG-3', 'notice', '{"kind":"catch-up","role":"architect","catch_up":{"generation":1,"launch":3}}'),
  ('RIG-3', 'notice', '{"kind":"catch-up","role":"architect","catch_up":{"generation":1,"launch":3,"relaunch":"retry"}}'),
  ('RIG-3', 'notice', '{"kind":"catch-up","role":"architect","catch_up":{"generation":1,"launch":2},"resend_of":19}');
delete from outbox;

do $$
declare
  violations text;
begin
  with expected(issue, effect, count) as (values
    ('RIG-3', 'notice:catch-up', 3),
    ('RIG-4', 'engine-attempt', 1),
    ('RIG-4', 'legacy-start', 1),
    ('RIG-5', 'engine-attempt', 1),
    ('RIG-5', 'legacy-start', 1),
    ('RIG-6', 'engine-attempt', 1),
    ('RIG-6', 'engine-architect-start', 1),
    ('RIG-6', 'pending-task', 1),
    ('RIG-7', 'pending-task', 1)
  ), observed as (
    select issue, effect, count(*) from a2_rig_activity where issue not in ('RIG-1', 'RIG-2')
      group by issue, effect
  )
  select string_agg(format('%s %s expected %s got %s', issue, effect, coalesce(e.count, 0), coalesce(o.count, 0)), '; ' order by issue, effect)
    into violations from expected e full join observed o using (issue, effect) where e.count is distinct from o.count;
  if violations is not null then
    raise exception 'wrong committed launch/task/catch-up audit: %', violations;
  end if;
end $$;
reset search_path;
drop schema :schema cascade;
