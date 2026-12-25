-- Roll back the writer stage first. After stopping clients that use the task form fields,
-- remove this reader's fields and restore its gates without dropping the live defect schema.
do $$
begin
    if exists (
        select 1 from graph_nodes n
        cross join lateral (
            select t.who from graph_tuples t
            where t.from_kind = n.kind and t.from_id = n.id
              and t.kind = 'version' and t.to_kind = 'value' and t.asserted
            order by t.seq desc limit 1
        ) latest
        where n.kind = 'supertag' and n.attributes @> '{"block_type":true,"version":25}'
          and latest.who->>'id' = 'block-schema-task-form-write'
    ) then
        raise exception 'roll back graph_supertags_task_form_write before graph_supertags_task_form_read' using errcode = '55000';
    end if;
end $$;

with defect as (
    select exists (select 1 from graph_nodes
        where kind = 'attribute' and id = 'plan_task/fixes_defect' and state = 'live') as live
), held as (
    select n.kind, n.id, member.key,
        greatest(prior.to_id::integer, case when defect.live then
            case when member.key = 'version' then 24 else 25 end
        end) as previous
    from graph_nodes n
    cross join lateral (values
        ('version', n.attributes->>'version'),
        ('creatable_since', n.attributes->>'creatable_since'),
        ('issue_tree_creatable_since', n.attributes->>'issue_tree_creatable_since')
    ) member(key, value)
    cross join defect
    cross join lateral (
        select t.seq, t.to_id, t.who from graph_tuples t
        where t.from_kind = n.kind and t.from_id = n.id
          and t.kind = member.key and t.to_kind = 'value' and t.asserted
        order by t.seq desc limit 1
    ) latest
    cross join lateral (
        select t.to_id from graph_tuples t
        where t.from_kind = n.kind and t.from_id = n.id
          and t.kind = member.key and t.to_kind = 'value' and t.asserted and t.seq < latest.seq
          and (defect.live or t.who->>'id' <> 'block-schema-plan-task-defect')
          and (member.key <> 'version' or t.who->>'id' not in ('block-schema-task-form-read', 'block-schema-task-form-write'))
        order by t.seq desc limit 1
    ) prior
    where ((member.key in ('creatable_since', 'issue_tree_creatable_since') and member.value in ('25', '26')
            and latest.who->>'id' = 'block-schema-task-form-read')
        or (member.key = 'version' and member.value = '24'
            and latest.who->>'id' in ('block-schema-task-form-read', 'block-schema-task-form-write-rollback')))
      and latest.to_id = member.value
      and n.kind in ('attribute', 'supertag')
      and (n.kind <> 'attribute' or n.id not in ('plan_task/role', 'plan_task/agent', 'plan_task/model'))
), changed as (
    update graph_nodes n set attributes = n.attributes || updates.members
    from (
        select kind, id, jsonb_object_agg(key, previous) as members
        from held group by kind, id
    ) updates
    where n.kind = updates.kind and n.id = updates.id
      and n.attributes || updates.members is distinct from n.attributes
    returning n.kind, n.id, updates.members
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select changed.kind, changed.id, member.key, 'value', member.value, now(),
    '{"kind":"system","id":"block-schema-task-form-read-rollback"}', 0, null, true
from changed cross join lateral jsonb_each_text(changed.members) member;

with removed as (
    update graph_nodes n set state = 'gone'
    where n.kind = 'attribute' and n.id in ('plan_task/role', 'plan_task/agent', 'plan_task/model') and n.state = 'live'
      and (select t.who->>'id' from graph_tuples t
        where t.from_kind = n.kind and t.from_id = n.id and t.kind = 'state'
          and t.to_kind = 'value' and t.to_id = 'live' and t.asserted
        order by t.seq desc limit 1) = 'block-schema-task-form-read'
      and (select t.who->>'id' from graph_tuples t
        where t.from_kind = n.kind and t.from_id = n.id
        order by t.seq desc limit 1) = 'block-schema-task-form-read'
    returning n.id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'attribute', removed.id, fact.kind, fact.destination, fact.value, now(),
    '{"kind":"system","id":"block-schema-task-form-read-rollback"}', 0, null, fact.asserted
from removed cross join (values ('state', 'value', 'gone', true), ('attribute_of', 'supertag', 'plan_task', false))
    fact(kind, destination, value, asserted);
