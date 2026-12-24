create table project_engine_delivery_admission (
    project_key text primary key references projects(key) on delete cascade
);

create table engine_cancelled_closes (
    issue_key text primary key references issues(key) on delete cascade
);

insert into engine_cancelled_closes(issue_key)
select i.key from (
    select distinct on (e.engine_issue_key) e.engine_issue_key, e.engine_payload->'payload'->>'reason' as reason
    from events e where e.engine_issue_key is not null and e.type='issue.status_changed'
    order by e.engine_issue_key, e.event_seq desc
) last_status join issues i on i.key=last_status.engine_issue_key
where i.status='done' and last_status.reason='cancelled_by_parent';

create table issue_eligibility (
    issue_key text primary key references issues(key) on delete cascade,
    eligible boolean not null,
    eligibility_revision bigint not null,
    unmet jsonb not null
);

create table project_engine_rank (
    project_key text primary key references projects(key) on delete cascade,
    rank_revision bigint not null,
    ordered_keys text[] not null
);

create table issue_experiment_assignments (
    issue_key text not null references issues(key) on delete cascade,
    experiment_id text not null,
    arm text not null,
    assigned_at timestamptz not null default clock_timestamp(),
    primary key (issue_key, experiment_id)
);

insert into issue_experiment_assignments(issue_key, experiment_id, arm, assigned_at)
select distinct on (t.to_id,n.attributes->>'experiment')
    t.to_id,n.attributes->>'experiment',n.attributes->>'variant',n.made_at
from workflow_nodes n join workflow_tuples t
    on t.from_kind=n.kind and t.from_id=n.id and t.to_kind='issue' and t.kind='part_of' and t.asserted
join issues i on i.key=t.to_id
where n.kind='step' and n.attributes->>'experiment'<>'' and n.attributes->>'variant'<>''
order by t.to_id,n.attributes->>'experiment',n.made_at,n.id;

create function carries_engine_legion_label(labels text[]) returns boolean
language sql immutable as $$
    select exists(select from unnest(labels) l(label) where lower(l.label collate "C")='legion')
$$;

create function engine_eligibility_inputs(keys text[])
returns table(issue_key text, eligible boolean, unmet jsonb)
language sql stable as $$
    select i.key, carries_engine_legion_label(i.labels)
           and j.unmet='[]'::jsonb, j.unmet
    from issues i
    left join project_engine_delivery_admission policy on policy.project_key=i.project_key
    cross join lateral (
        select coalesce(jsonb_agg(jsonb_build_object(
            'blocker_key', b.key,
            'waiting_on', case when policy.project_key is not null or c.issue_key is not null then 'delivery' else 'close' end,
            'pull_requests', ds.wanted
        ) order by b.key), '[]'::jsonb) as unmet
        from issue_links l
        join issues b on b.key=l.target_key
        left join engine_cancelled_closes c on c.issue_key=b.key
        left join work_delivery_sets w on w.issue_key=b.key and w.delivers='repository' and w.invalidated_at_revision is null
        cross join lateral (
            select coalesce(jsonb_agg(jsonb_build_object('repo', p.repo, 'number', p.number)
                order by p.repo, p.number) filter (where f.number is null), '[]'::jsonb) as wanted,
                count(*) > 0 and count(f.number) = count(*) as delivered
            from jsonb_to_recordset(w.pull_requests) p(repo text, number bigint, task_id text)
            left join work_pr_finalized f on f.issue_key=b.key and f.repo=lower(p.repo)
                and f.number=p.number and f.task_id=p.task_id and f.outcome='merged' and f.protected_base
        ) ds
        where l.issue_key=i.key and l.kind='blocked_by'
          and not (b.status='done' and c.issue_key is null)
          and not (policy.project_key is not null and ds.delivered)
    ) j
    where i.key=any(keys)
$$;

insert into issue_eligibility (issue_key, eligible, eligibility_revision, unmet)
select issue_key, eligible, 0, unmet from engine_eligibility_inputs(array(
    select i.key from issues i where carries_engine_legion_label(i.labels)
));

create function project_engine_eligibility(keys text[]) returns void language plpgsql as $$
begin
    with inputs as materialized (
        select n.*, coalesce(p.eligible,false) is distinct from n.eligible as changed
        from engine_eligibility_inputs(keys) n left join issue_eligibility p using (issue_key)
    ), saved as (
        insert into issue_eligibility as p(issue_key, eligible, eligibility_revision, unmet)
        select n.issue_key, n.eligible, n.changed::int, n.unmet from inputs n
        where n.eligible or n.unmet <> '[]'::jsonb or exists(select from issue_eligibility row where row.issue_key=n.issue_key)
        order by n.issue_key
        on conflict(issue_key) do update set eligible=excluded.eligible,
            eligibility_revision=p.eligibility_revision + (p.eligible is distinct from excluded.eligible)::int,
            unmet=excluded.unmet
        where (p.eligible,p.unmet) is distinct from (excluded.eligible,excluded.unmet)
        returning *
    )
    insert into events(engine_issue_key, seq, type, actor, payload, notify, engine_payload)
    select i.key, 0, 'issue.eligibility_changed', '{"kind":"system","id":"dispatch-eligibility"}', '{}', false,
        jsonb_build_object('run_epoch', i.run_epoch, 'mode', i.mode, 'mode_epoch', i.mode_epoch,
            'payload', jsonb_build_object('eligible', s.eligible, 'eligibility_revision', s.eligibility_revision))
    from saved s join inputs n using (issue_key) join issues i on i.key=s.issue_key
    where n.changed order by i.project_key, i.key;
end
$$;

create function engine_eligibility_source_change() returns trigger language plpgsql as $$
declare
    sources text[];
begin
    if tg_table_name='issue_links' then
        if tg_op <> 'INSERT' and old.kind='blocked_by' then sources := array_append(sources, old.issue_key); end if;
        if tg_op <> 'DELETE' and new.kind='blocked_by' then sources := array_append(sources, new.issue_key); end if;
    else
        if tg_table_name='issues' then
            sources := array[new.key];
        else
            if tg_op <> 'INSERT' then sources := array_append(sources, old.issue_key); end if;
            if tg_op <> 'DELETE' then sources := array_append(sources, new.issue_key); end if;
        end if;
        sources := sources || array(select distinct l.issue_key from issue_links l
            where l.kind='blocked_by' and l.target_key=any(sources));
    end if;
    if cardinality(sources)>0 then perform project_engine_eligibility(sources); end if;
    return null;
end
$$;

create function record_engine_cancelled_close() returns trigger language plpgsql as $$
begin
    if new.engine_payload->'payload'->>'reason'='cancelled_by_parent' then
        insert into engine_cancelled_closes(issue_key) values(new.engine_issue_key) on conflict do nothing;
    elsif new.engine_payload->'payload'->>'old_status'='done' then
        delete from engine_cancelled_closes where issue_key=new.engine_issue_key;
    end if;
    return null;
end
$$;

create trigger record_engine_cancelled_close after insert on events for each row
    when (new.engine_issue_key is not null and new.type='issue.status_changed')
    execute function record_engine_cancelled_close();

create constraint trigger engine_eligibility_new_issue after insert on issues
    deferrable initially deferred for each row when (carries_engine_legion_label(new.labels))
    execute function engine_eligibility_source_change();
create constraint trigger engine_eligibility_issue_changed after update of status,labels on issues
    deferrable initially deferred for each row
    when ((old.status='done') is distinct from (new.status='done')
        or carries_engine_legion_label(old.labels) is distinct from carries_engine_legion_label(new.labels))
    execute function engine_eligibility_source_change();
create constraint trigger engine_eligibility_link after insert or update or delete on issue_links
    deferrable initially deferred for each row execute function engine_eligibility_source_change();
create constraint trigger engine_eligibility_delivery_set after insert or update or delete on work_delivery_sets
    deferrable initially deferred for each row execute function engine_eligibility_source_change();
create constraint trigger engine_eligibility_delivery_receipt after insert or update or delete on work_pr_finalized
    deferrable initially deferred for each row execute function engine_eligibility_source_change();
