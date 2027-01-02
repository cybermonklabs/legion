-- A controller or managing architect's Todo cannot clear a stop the issue owned as a root.
-- Only a person's Todo while the Legion label is present can clear that stop, even after reparenting.
set local lock_timeout = '3s';

create or replace view public.workflow_task_issue_lifecycle with (security_invoker = on) as
with writes as not materialized (
    select issue_key, id, seq, payload->>'status' as status, payload->>'status_role' as role,
        nullif(payload->>'parent', '') is null as root,
        coalesce(actor->>'kind' = 'user' and actor->>'id' <> '' or payload->>'status_role' = 'person', false) as person,
        coalesce(payload->'labels' @? '$[*] ? (@ like_regex "^legion$" flag "i")', false) as labeled,
        coalesce(payload->'changed' @> '"status"'::jsonb, false) as moved,
        coalesce(payload->>'legion_label_change' = 'removed', false) as removed_label,
        payload->>'status_rights' = 'true' as status_rights,
        payload->>'todo_after_stop' as stop_proof
    from public.events where issue_key is not null and type = 'issue.updated'
), stops as not materialized (
    select issue_key, id, seq, root, labeled or removed_label as legion from writes
    where removed_label or status = 'backlog' and status_rights and not moved
        or moved and status in ('backlog', 'icebox', 'triage') and (person or role = 'controller')
), todos as not materialized (
    select w.issue_key, w.id, w.seq, w.root, w.person, w.labeled
    from writes w where w.status = 'todo' and not w.removed_label
        and (w.moved and (w.person or w.role in ('controller', 'managing_architect'))
            or w.person and w.labeled and w.stop_proof = (
                select max(h.seq)::text from (
                    select s.seq from stops s where s.issue_key = w.issue_key and s.seq < w.seq
                    union all
                    select n.seq from public.events n
                    where n.issue_key = w.issue_key and n.type = 'issue.stopped' and n.seq < w.seq
                ) h))
)
select issue_key, id, seq, true as stops_work from stops
union all
select r.issue_key, r.id, r.seq, false as stops_work from todos r
where r.person and r.labeled or (r.person or not r.root) and not coalesce((
    select h.stops_work from (
        (select s.seq, true as stops_work from stops s
         where s.issue_key = r.issue_key and s.root and (not r.person or s.legion)
            and s.seq < r.seq order by s.seq desc limit 1)
        union all
        (select p.seq, false as stops_work from todos p
         where p.issue_key = r.issue_key and p.person and p.labeled and p.seq < r.seq order by p.seq desc limit 1)
    ) h order by h.seq desc limit 1
), false);
