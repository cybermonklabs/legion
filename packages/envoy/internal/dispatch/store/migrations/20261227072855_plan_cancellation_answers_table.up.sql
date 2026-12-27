-- An accepted plan cancellation is kept in workflow_plan_cancellation_answers: one row for each plan
-- and document version, with the request, the answer, the plan event of the write (event_id) and
-- every event the write committed (event_ids, empty where the writer kept only the plan event). A
-- retry reads it there after a later plan version is selected.
--
-- Earlier images keep the answer in workflow_nodes.plan_cancellation_answers, as
-- {"<version>": {body, record, event_id, event_ids?}}, which 20261225092611 adds, or in this table
-- without event_ids, which another text of that version created. Such an image may run beside this
-- build or replace it in an image rollback, wherever the runner admits the text it recorded of
-- 20261225092611, so the column stays, and two triggers keep both shapes in step in the writer's
-- own transaction: an answer written to either reaches the other, and a write that would give one
-- plan version a second, different answer in either shape is refused, so neither loses the answer
-- it holds. Before it copies anything, the migration refuses a plan version whose two shapes
-- already hold different answers, naming both; then it copies each answer into the shape that
-- lacks it.
--
-- Each shape is created where it is missing, so the migration also converts a database that ran
-- the other text, should a replaces line in 20261225092611 admit one. The column is added in a
-- block that looks first, because ALTER TABLE takes ACCESS EXCLUSIVE on workflow_nodes even when IF
-- NOT EXISTS finds the column, and that lock would hold off every read of the table until commit.

do $$
begin
  if not exists (select from pg_attribute
      where attrelid = 'workflow_nodes'::regclass and attname = 'plan_cancellation_answers' and not attisdropped) then
    alter table workflow_nodes add column plan_cancellation_answers jsonb not null default '{}'::jsonb;
  end if;
end;
$$;

create table if not exists workflow_plan_cancellation_answers (
  plan_kind text generated always as ('plan'::text) stored not null,
  plan_id text not null,
  plan_version bigint not null,
  request_body jsonb not null,
  answer jsonb not null,
  event_id bigint not null,
  primary key (plan_id, plan_version),
  foreign key (plan_kind, plan_id) references workflow_nodes (kind, id) on delete cascade
);

alter table workflow_plan_cancellation_answers add column if not exists event_ids bigint[] not null default '{}';

-- The member a row is under its version's key in the column.
create function plan_cancellation_answer_member(request_body jsonb, answer jsonb, event_id bigint, event_ids bigint[])
returns jsonb language sql immutable parallel safe
return jsonb_build_object('body', request_body, 'record', answer, 'event_id', event_id)
  || case when cardinality(event_ids) = 0 then '{}'::jsonb else jsonb_build_object('event_ids', to_jsonb(event_ids)) end;

-- The events a member's replay observes: its event_ids, else its plan event alone.
create function plan_cancellation_answer_compared(member jsonb)
returns jsonb language sql immutable parallel safe
return jsonb_build_object('body', member->'body', 'record', member->'record', 'event_id', member->'event_id',
  'event_ids', case jsonb_typeof(member->'event_ids')
    when 'array' then case when jsonb_array_length(member->'event_ids') > 0 then member->'event_ids' else jsonb_build_array(member->'event_id') end
    else jsonb_build_array(member->'event_id') end);

create function plan_cancellation_answer_event_ids(member jsonb)
returns bigint[] language sql immutable parallel safe
return array(
  select id::bigint
  from jsonb_array_elements_text(case jsonb_typeof(member->'event_ids') when 'array' then member->'event_ids' else '[]'::jsonb end)
    with ordinality listed (id, place)
  order by place);

do $$
declare
  differing text;
begin
  select string_agg(format('plan %s version %s holds %s', plan_id, plan_version, members), '; ' order by plan_id, plan_version)
  into differing
  from (
    select plan_id, plan_version, string_agg(distinct member::text, ' and ') members
    from (
      select plan.id plan_id, saved.key::bigint plan_version, saved.value member
      from workflow_nodes plan, jsonb_each(plan.plan_cancellation_answers) saved
      where plan.kind = 'plan'
      union all
      select plan_id, plan_version, plan_cancellation_answer_member(request_body, answer, event_id, event_ids)
      from workflow_plan_cancellation_answers
    ) answers
    group by plan_id, plan_version
    having count(distinct plan_cancellation_answer_compared(member)) > 1
  ) conflicts;
  if differing is not null then
    raise exception 'two different accepted cancellation answers for one plan version, in workflow_nodes.plan_cancellation_answers and workflow_plan_cancellation_answers; nothing was copied: %', differing
      using hint = 'Keep the answer the plan version accepted in both places, remove the other, and migrate again.';
  end if;
end;
$$;

create function plan_cancellation_answers_from_column() returns trigger language plpgsql as $$
declare
  saved record;
  held jsonb;
begin
  for saved in select key, value from jsonb_each(new.plan_cancellation_answers) loop
    if tg_op = 'UPDATE' then
      continue when old.plan_cancellation_answers->saved.key = saved.value;
    end if;
    select plan_cancellation_answer_member(request_body, answer, event_id, event_ids) into held
    from workflow_plan_cancellation_answers
    where plan_id = new.id and plan_version = saved.key::bigint;
    if not found then
      insert into workflow_plan_cancellation_answers (plan_id, plan_version, request_body, answer, event_id, event_ids)
      values (new.id, saved.key::bigint, saved.value->'body', saved.value->'record', (saved.value->>'event_id')::bigint,
        plan_cancellation_answer_event_ids(saved.value));
    elsif plan_cancellation_answer_compared(held) <> plan_cancellation_answer_compared(saved.value) then
      raise exception 'plan % version % already accepted the cancellation answer %, and a write to workflow_nodes.plan_cancellation_answers gives it %',
        new.id, saved.key, held, saved.value;
    end if;
  end loop;
  return null;
end;
$$;

create function plan_cancellation_answers_to_column() returns trigger language plpgsql as $$
declare
  written jsonb := plan_cancellation_answer_member(new.request_body, new.answer, new.event_id, new.event_ids);
  held jsonb;
begin
  select plan_cancellation_answers->(new.plan_version::text) into held
  from workflow_nodes
  where kind = 'plan' and id = new.plan_id
  for update;
  if held is null then
    update workflow_nodes
    set plan_cancellation_answers = plan_cancellation_answers || jsonb_build_object(new.plan_version::text, written)
    where kind = 'plan' and id = new.plan_id;
  elsif plan_cancellation_answer_compared(held) <> plan_cancellation_answer_compared(written) then
    raise exception 'plan % version % already accepted the cancellation answer %, and a write to workflow_plan_cancellation_answers gives it %',
      new.plan_id, new.plan_version, held, written;
  end if;
  return null;
end;
$$;

create trigger plan_cancellation_answers_from_column after insert or update of plan_cancellation_answers on workflow_nodes
  for each row when (new.kind = 'plan' and new.plan_cancellation_answers <> '{}'::jsonb)
  execute function plan_cancellation_answers_from_column();

create trigger plan_cancellation_answers_to_column after insert or update on workflow_plan_cancellation_answers
  for each row execute function plan_cancellation_answers_to_column();

insert into workflow_plan_cancellation_answers (plan_id, plan_version, request_body, answer, event_id, event_ids)
select plan.id, saved.key::bigint, saved.value->'body', saved.value->'record', (saved.value->>'event_id')::bigint,
  plan_cancellation_answer_event_ids(saved.value)
from workflow_nodes plan, jsonb_each(plan.plan_cancellation_answers) saved
where plan.kind = 'plan'
on conflict (plan_id, plan_version) do nothing;

update workflow_nodes plan
set plan_cancellation_answers = plan.plan_cancellation_answers || missing.members
from (
  select held.plan_id, jsonb_object_agg(held.plan_version::text,
    plan_cancellation_answer_member(held.request_body, held.answer, held.event_id, held.event_ids)) members
  from workflow_plan_cancellation_answers held
  join workflow_nodes node on node.kind = 'plan' and node.id = held.plan_id
  where not node.plan_cancellation_answers ? held.plan_version::text
  group by held.plan_id
) missing
where plan.kind = 'plan' and plan.id = missing.plan_id;
