-- Name existing merge duties without rewriting their slots.

with selected as (
    select distinct on (membership.to_id)
           membership.to_id as issue_key, node.id, node.attributes
    from workflow_tuples membership
    join workflow_nodes node on node.kind = membership.from_kind and node.id = membership.from_id
    join issues issue on issue.key = membership.to_id
    where membership.from_kind = 'plan' and membership.kind = 'part_of'
      and membership.to_kind = 'issue' and membership.asserted
    order by membership.to_id, coalesce((node.attributes->>'generation')::bigint, 0) desc,
             node.made_at desc, node.id collate "C" desc
), tasks as (
    select selected.id, selected.issue_key, selected.attributes->>'generation' as generation, task.body,
           coalesce(nullif(task.body->>'slot_key', ''), nullif(task.body->>'block_id', ''), 'default/' || (task.body->>'id')) as task_key,
           coalesce(task.body->>'child_issue', '') = '' and
               (task.body->>'role' in ('implementer', 'joiner') or task.body->>'type' in ('implementation', 'joining')) as produces_work
    from selected cross join lateral jsonb_array_elements(selected.attributes->'tasks') as task(body)
    where not (selected.attributes ? 'merge_mode')
      and nullif(task.body->>'role', '') is not null
), mergers as (
    select task.id, task.issue_key, task.task_key, task.body->>'id' as slug, merger.task_key as merge_key
    from tasks task
    join workflow_task_slots source using (issue_key, task_key)
    join workflow_task_slots merger on merger.issue_key = task.issue_key and not merger.cancelled
      and merger.task_key = 'generated/merger/' || task.generation || '/' || task.task_key
    where not source.cancelled and coalesce(source.merges, (task.body->>'merges')::boolean,
        task.produces_work and not exists (
            select from tasks consumer
            where consumer.issue_key = task.issue_key and consumer.produces_work and (
                consumer.body->'needs' ? (task.body->>'id')
                or consumer.body @> jsonb_build_object('qualified_needs', jsonb_build_array(jsonb_build_object(
                    'issue', task.issue_key, 'task_key', task.task_key)))
            )
        ))
), waits as (
    select consumer.id, consumer.task_key,
           jsonb_object_agg(merger.issue_key || '/' || merger.task_key, merger.merge_key) as inputs
    from tasks consumer
    join mergers merger on (
        merger.issue_key = consumer.issue_key and consumer.body->'needs' ? merger.slug
        or consumer.body @> jsonb_build_object('qualified_needs', jsonb_build_array(jsonb_build_object(
            'issue', merger.issue_key, 'task_key', merger.task_key)))
    )
    where coalesce(consumer.body->>'role', '') not in ('tester', 'reviewer', 'acceptance', 'joiner')
      and coalesce(consumer.body->>'type', '') not in ('testing', 'reviewing', 'joining')
      and not jsonb_path_exists(consumer.body, '$.attests[0]')
    group by consumer.id, consumer.task_key
), compiled as (
    select distinct tasks.id,
           coalesce((select jsonb_object_agg(task_key, merge_key) from mergers where mergers.id = tasks.id), '{}'::jsonb) as slots,
           coalesce((select jsonb_object_agg(task_key, inputs) from waits where waits.id = tasks.id), '{}'::jsonb) as waits
    from tasks
), changed as (
    update workflow_nodes node
    set attributes = node.attributes || jsonb_build_object('legacy_merge_slots', compiled.slots, 'legacy_merge_waits', compiled.waits)
    from compiled where node.kind = 'plan' and node.id = compiled.id
      and not (node.attributes ? 'legacy_merge_waits')
    returning node.id, compiled.slots, compiled.waits
)
insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
select 'plan', id, fact.kind, 'value', fact.value, now(),
       '{"kind":"system","id":"explicit-merge-task-schema"}'::jsonb, 0, true
from changed cross join lateral (values ('legacy_merge_slots', slots::text), ('legacy_merge_waits', waits::text)) fact(kind, value);

with attribute as (
    select jsonb_build_object('kind', 'string', 'since', 27, 'creatable_since', 27,
        'name', 'merge_of', 'store_name', 'merge_of', 'position',
        1 + coalesce(max((node.attributes->>'position')::int), 0)) as members
    from graph_nodes node where node.kind = 'attribute' and node.id like 'plan_task/%'
)
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
select 'attribute', 'plan_task/merge_of', 'attribute', 'project', 'live', members, now(),
       '{"kind":"system","id":"explicit-merge-task-schema"}'::jsonb, 0
from attribute;

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
select 'attribute', node.id, member.key, 'value', member.value, now(), node.made_by, 0, true
from graph_nodes node cross join lateral jsonb_each_text(node.attributes) member
where node.kind = 'attribute' and node.id = 'plan_task/merge_of'
union all
select 'attribute', 'plan_task/merge_of', relation.kind, relation.target_kind, relation.target, now(),
       '{"kind":"system","id":"explicit-merge-task-schema"}'::jsonb, 0, true
from (values ('state','value','live'), ('visibility','value','project'), ('attribute_of','supertag','plan_task'))
  relation(kind, target_kind, target);

with changed as (
    update graph_nodes set attributes = jsonb_set(attributes, '{version}', '27'::jsonb)
    where kind = 'supertag' and attributes @> '{"block_type":true}'
      and (attributes->>'version')::int < 27
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
select 'supertag', id, 'version', 'value', '27', now(),
       '{"kind":"system","id":"explicit-merge-task-schema"}'::jsonb, 0, true
from changed;

create function public.preserve_selected_merge_tasks() returns trigger
language plpgsql
as $$
begin
    if new.attributes->>'merge_mode' = 'explicit'
       and pg_catalog.current_setting('dispatch.explicit_merge_plan', true) = new.id then
        if (old.attributes->'merge_mode', old.attributes->'version', old.attributes->'tasks')
               is distinct from (new.attributes->'merge_mode', new.attributes->'version', new.attributes->'tasks')
           and not exists (select from public.named_merge_activation where activated_at is not null) then
            raise exception using errcode = 'check_violation',
                constraint = 'workflow_nodes_named_merge_reader_activation',
                message = 'the deployment has not confirmed that every serving Dispatch process is compatible with named merge tasks';
        end if;
        return new;
    end if;
    if old.attributes ? 'merge_mode' or new.attributes ? 'merge_mode' or (
        not (old.attributes = '{}'::jsonb
             and coalesce(pg_catalog.current_setting('dispatch.imported_legacy_merge_plan', true), '') = new.id)
        and exists (
        select
        from pg_catalog.jsonb_array_elements(new.attributes->'tasks') as edited(body)
        where edited.body->>'role' = 'merger'
          and not exists (
              select
              from pg_catalog.jsonb_array_elements(old.attributes->'tasks') as prior(body)
              where prior.body = edited.body
          )
    )) then
        raise exception using errcode = 'check_violation',
            constraint = 'workflow_nodes_preserve_selected_merge_tasks',
            message = 'this writer cannot replace the selected merge graph';
    end if;
    if old.attributes ? 'legacy_merge_waits'
       and not (old.attributes ? 'merge_mode' or new.attributes ? 'merge_mode')
       and pg_catalog.current_setting('dispatch.validated_legacy_merge_plan', true) = new.id then
        return new;
    end if;
    if not (old.attributes ? 'merge_mode' or old.attributes ? 'legacy_merge_waits') then
        if exists (
            select from (
                select plan.id, plan.made_at, plan.attributes,
                       coalesce((plan.attributes->>'generation')::bigint, 0) as generation
                from public.workflow_tuples membership
                join public.workflow_nodes plan on plan.kind = membership.from_kind and plan.id = membership.from_id
                join public.issues issue on issue.key = membership.to_id
                where membership.from_kind = 'plan' and membership.kind = 'part_of'
                  and membership.to_kind = 'issue' and membership.to_id = new.attributes->>'issue'
                  and membership.asserted
                order by generation desc, plan.made_at desc, plan.id collate "C" desc
                limit 1
            ) selected
            where (selected.attributes ? 'merge_mode' or selected.attributes ? 'legacy_merge_waits')
              and (coalesce((new.attributes->>'generation')::bigint, 0), new.made_at, new.id collate "C")
                  >= (selected.generation, selected.made_at, selected.id collate "C")
        ) then
            raise exception using errcode = 'check_violation',
                constraint = 'workflow_nodes_preserve_selected_merge_tasks',
                message = 'this writer cannot replace the selected merge graph';
        end if;
        return new;
    end if;
    if exists (
        select
        from pg_catalog.jsonb_array_elements(old.attributes->'tasks') with ordinality as prior(body, position)
        full join pg_catalog.jsonb_array_elements(new.attributes->'tasks') with ordinality as edited(body, position)
          using (position)
        where (prior.body - array['text','guidance','role_prompt','block_id','slot_key'])
                  is distinct from (edited.body - array['text','guidance','role_prompt','block_id','slot_key'])
           or coalesce(nullif(prior.body->>'slot_key', ''), nullif(prior.body->>'block_id', ''), 'default/' || (prior.body->>'id'))
                  is distinct from coalesce(nullif(edited.body->>'slot_key', ''), nullif(edited.body->>'block_id', ''), 'default/' || (edited.body->>'id'))
           or coalesce(prior.body->>'block_id', '') <> '' and
                  (prior.body->>'block_id') is distinct from (edited.body->>'block_id')
    )
    then
        raise exception using errcode = 'check_violation',
            constraint = 'workflow_nodes_preserve_selected_merge_tasks',
            message = 'this writer cannot replace the selected merge graph';
    end if;
    return new;
end
$$;

-- An earlier Dispatch keeps unknown plan attributes but replaces the entire tasks array.
create trigger workflow_nodes_preserve_selected_merge_tasks before update of attributes on public.workflow_nodes
for each row when (old.kind = 'plan' and old.attributes is distinct from new.attributes)
execute function public.preserve_selected_merge_tasks();
