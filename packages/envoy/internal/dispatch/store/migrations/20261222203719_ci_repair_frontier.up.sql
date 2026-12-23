-- The old view remains the reference and serves reads for a single head. Project only the
-- selected heads here; do not start from the global askable/quiet sets to refresh a batch.
create function ci_repair_frontier_project(p_repos text[], p_heads text[])
returns setof ci_repair_needs language sql stable as $$
with keys as materialized (
    select distinct k.repo, k.sha from unnest(p_repos, p_heads) as k(repo, sha)
),
runs as materialized (
    select r.check_run_id, r.repo, r.head_sha, r.check_suite_id, r.app_id, r.status, r.stub, r.gone,
        r.first_stored_at, r.first_delivery_at, r.last_delivery_at, r.read_at, r.read_status,
        r.unresolved, r.unresolved_at, r.body_omitted
    from keys k join ci_check_runs r on lower(r.repo) = k.repo and r.head_sha = k.sha
),
suites as materialized (
    select s.check_suite_id, s.repo, s.head_sha, s.app_id, s.status, s.stub, s.gone,
        s.first_stored_at, s.last_delivery_at, s.ok_read_at, s.read_at, s.read_status,
        s.latest_check_runs_count, s.body_omitted
    from keys k join ci_check_suites s on lower(s.repo) = k.repo and s.head_sha = k.sha
),
attempts as materialized (
    select w.run_id, w.repo, w.head_sha, w.check_suite_id, w.run_attempt, w.status, w.stub, w.gone,
        w.first_stored_at, w.first_delivery_at, w.last_delivery_at, w.read_at, w.read_status
    from keys k join ci_workflow_runs w on lower(w.repo) = k.repo and w.head_sha = k.sha
),
jobs as materialized (
    select j.job_id, j.repo, j.head_sha, j.run_id, j.run_attempt, j.status, j.first_stored_at, j.last_delivery_at
    from keys k join ci_workflow_jobs j on lower(j.repo) = k.repo and j.head_sha = k.sha
),
statuses as materialized (
    select c.repo, c.head_sha, c.context, c.first_stored_at, c.last_delivery_at,
        c.read_at, c.read_status, c.body_omitted
    from keys k join ci_commit_statuses c on lower(c.repo) = k.repo and c.head_sha = k.sha
),
last_deliveries as (
    select lower(d.repo) as repo, d.head_sha, max(d.last_delivery_at) as at
    from (
        select repo, head_sha, last_delivery_at from runs
        union all select repo, head_sha, last_delivery_at from suites
        union all select repo, head_sha, last_delivery_at from attempts
        union all select repo, head_sha, last_delivery_at from jobs
        union all select repo, head_sha, last_delivery_at from statuses
    ) d group by lower(d.repo), d.head_sha
),
named_suites as materialized (
    select distinct on (r.repo, r.head_sha, r.check_suite_id) r.check_suite_id as suite_id,
        r.repo, r.head_sha, coalesce(r.first_delivery_at, r.first_stored_at) as named_at
    from runs r where not r.stub and r.app_id = 15368 and r.check_suite_id <> 0
    order by r.repo, r.head_sha, r.check_suite_id, coalesce(r.first_delivery_at, r.first_stored_at)
),
-- Head-qualified rows tell us which suite IDs can contribute. The operands of the
-- suite rules are global by ID, not limited to the refreshed head of a fact.
suite_keys as materialized (
    select s.check_suite_id as id from suites s where not s.stub and s.status = 'completed'
    union select n.suite_id from named_suites n
    union select r.check_suite_id from runs r
        where not r.stub and r.status <> 'completed' and r.check_suite_id is not null
    union select w.check_suite_id from attempts w
        where not w.stub and w.status <> 'completed' and w.check_suite_id is not null
),
suite_inputs as materialized (
    select k.id, s.check_suite_id is not null and not s.stub as present,
        s.status, s.completed_attempt, s.updated_at, s.app_id, s.gone, s.read_at, s.read_status,
        s.last_delivery_at, coalesce(greatest(s.last_delivery_at, s.ok_read_at), s.first_stored_at) as proof_at,
        coalesce(a.newest, 0) as newest, a.newest_started, a.completed_proofs,
        a.newest is not null as has_workflow, coalesce(a.has_open, false) as has_open,
        coalesce(held.status = 'completed' and not held.stub and not held.gone
            and held.latest_check_runs_count > 0, false) as needs_count
    from suite_keys k left join ci_check_suites s on s.check_suite_id = k.id
    left join suites held on held.check_suite_id = k.id
    cross join lateral (
        select max(w.run_attempt) as newest, (array_agg(w.run_started_at order by w.run_attempt desc))[1] as newest_started,
            array_agg(w.proof_at) filter (where w.run_attempt = w.newest and w.status = 'completed') as completed_proofs,
            bool_or(w.status <> 'completed') as has_open
        from (
            select run_attempt, run_started_at, status, max(run_attempt) over () as newest,
                coalesce(greatest(last_delivery_at, ok_read_at), first_stored_at) as proof_at
            from ci_workflow_runs where check_suite_id = k.id and not stub
        ) w
    ) a
),
suite_facts as materialized (
    select s.*, placed.n as placed_runs,
        s.present and s.status = 'completed' and case
            when s.newest <= 1 then true
            when s.newest_started is not null and s.updated_at > s.newest_started then true
            when s.newest_started is not null and s.updated_at < s.newest_started then false
            else coalesce(s.completed_attempt, 0) >= s.newest
                and coalesce(placed.latest_activity <= s.updated_at, true)
        end as current_completion
    from suite_inputs s cross join lateral (
        -- Attempt 0 or 1 counts every whole run. Only a re-run needs job placement;
        -- when a job exists, its attempt wins over a listing's attempt.
        select count(*) as n, max(r.activity) as latest_activity from (
            select null::timestamptz as activity
            from ci_check_runs r where s.newest <= 1 and s.needs_count and r.check_suite_id = s.id and not r.stub
            union all
            select greatest(r.started_at, r.completed_at)
            from ci_check_runs r left join ci_workflow_jobs j on j.job_id = r.check_run_id
            where s.newest > 1 and r.check_suite_id = s.id and not r.stub
                and (s.needs_count or s.present and s.status = 'completed'
                    and coalesce(s.completed_attempt, 0) >= s.newest
                    and (s.newest_started is null or s.updated_at = s.newest_started))
                and coalesce(j.run_attempt, r.listed_attempt) = s.newest
        ) r
    ) placed
),
missing_jobs as materialized (
    select j.*, coalesce(held.read_at, remote.read_at) as read_at,
        coalesce(held.read_status, remote.read_status) as read_status,
        coalesce(held.gone, remote.gone, false) as gone
    from jobs j left join runs held on held.check_run_id = j.job_id
    left join lateral (
        select r.check_run_id, r.stub, r.status, r.read_at, r.read_status, r.gone
        from ci_check_runs r where held.check_run_id is null and r.check_run_id = j.job_id
        offset 0
    ) remote on true
    where j.status = 'completed' and (coalesce(held.check_run_id, remote.check_run_id) is null
        or coalesce(held.stub, remote.stub) or coalesce(held.status, remote.status) <> 'completed')
),
needs (kind, object_id, object_name, repo, head_sha, suite_id, attempt, need, origin,
    read_at, read_status, gone, can_hold, requests) as (
    -- 1: open check run after a current completion of its suite or workflow run.
    select 'check_run'::text, r.check_run_id, ''::text, r.repo, r.head_sha, r.check_suite_id, 0, 1,
        p.origin, r.read_at, r.read_status, r.gone, coalesce(r.app_id, 0) in (0, 15368), 1
    from runs r join suite_facts f on f.id = r.check_suite_id cross join lateral (
        select min(proof.at) as origin from (
            select f.proof_at as at where f.current_completion
            union all
            select unnest(f.completed_proofs)
        ) proof where proof.at > coalesce(r.first_delivery_at, r.first_stored_at)
    ) p where not r.stub and r.status <> 'completed' and p.origin is not null
    union all
    -- 2: a named suite missing its newest workflow run's completion.
    select 'check_suite', n.suite_id, '', n.repo, n.head_sha, n.suite_id, 0, 2,
        proof.at, f.read_at, f.read_status, coalesce(f.gone, false), true, 1
    from named_suites n join suite_facts f on f.id = n.suite_id
    cross join lateral unnest(f.completed_proofs) proof(at)
    where not f.current_completion
    union all
    -- 3: a current completed suite short of its newest-attempt runs.
    select 'suite_runs', s.check_suite_id, '', s.repo, s.head_sha, s.check_suite_id,
        greatest(f.newest, 1), 3,
        coalesce(greatest(s.last_delivery_at, s.ok_read_at), s.first_stored_at),
        listing.read_at, listing.read_status, s.gone, coalesce(s.app_id, 0) in (0, 15368),
        greatest(1, (s.latest_check_runs_count + 99) / 100)
    from suites s join suite_facts f on f.id = s.check_suite_id cross join lateral (
        select read.read_at, read.read_status from (
            select s.read_at, s.read_status
            union all
            select r.read_at, r.read_status from ci_check_runs r
            where r.check_suite_id = s.check_suite_id and not r.stub and r.listed_attempt is not null
        ) read order by read.read_at desc nulls last limit 1
    ) listing where f.current_completion and s.latest_check_runs_count > f.placed_runs
    union all
    -- 4: a run unsettled by a conflicting update.
    select 'check_run', r.check_run_id, '', r.repo, r.head_sha, r.check_suite_id, 0, 4,
        r.unresolved_at, r.read_at, r.read_status, r.gone, coalesce(r.app_id, 0) in (0, 15368), 1
    from runs r where not r.stub and r.unresolved and r.unresolved_at is not null
    union all
    -- 5: a run, suite or status last delivered without its body.
    select 'check_run', r.check_run_id, '', r.repo, r.head_sha, coalesce(r.check_suite_id, 0), 0, 5,
        coalesce(r.last_delivery_at, r.first_stored_at), r.read_at, r.read_status, r.gone,
        coalesce(r.app_id, 0) in (0, 15368), 1
    from runs r where not r.stub and r.body_omitted
    union all
    select 'check_suite', s.check_suite_id, '', s.repo, s.head_sha, s.check_suite_id, 0, 5,
        coalesce(s.last_delivery_at, s.first_stored_at), s.read_at, s.read_status, s.gone,
        coalesce(s.app_id, 0) in (0, 15368), 1
    from suites s where not s.stub and s.body_omitted
    union all
    select 'status', 0::bigint, c.context, c.repo, c.head_sha, 0::bigint, 0, 5,
        coalesce(c.last_delivery_at, c.first_stored_at), c.read_at, c.read_status, false, false, 1
    from statuses c where c.body_omitted
    union all
    -- 6: a completed job missing its check run's completion.
    select 'check_run', j.job_id, '', j.repo, j.head_sha,
        coalesce(w.check_suite_id, 0), 0, 6, coalesce(j.last_delivery_at, j.first_stored_at),
        j.read_at, j.read_status, j.gone, true, 1
    from missing_jobs j
    left join ci_workflow_runs w on w.run_id = j.run_id and w.run_attempt = j.run_attempt and not w.stub
    union all
    -- 7: a missing workflow run attempt among its newest 100 attempts.
    select 'workflow_run', newest.run_id, '', newest.repo, newest.head_sha, coalesce(above.check_suite_id, 0),
        k.attempt, 7, above.at, stub.read_at, stub.read_status, coalesce(stub.gone, false), true, 1
    from (
        select distinct on (w.repo, w.head_sha, w.run_id) w.run_id, w.repo, w.head_sha, w.run_attempt
        from attempts w where not w.stub order by w.repo, w.head_sha, w.run_id, w.run_attempt desc
    ) newest
    cross join lateral generate_series(greatest(1, newest.run_attempt - 99), newest.run_attempt - 1) as k(attempt)
    cross join lateral (
        select w.check_suite_id, coalesce(w.first_delivery_at, w.first_stored_at) as at
        from ci_workflow_runs w where w.run_id = newest.run_id and w.run_attempt > k.attempt and not w.stub
        order by w.run_attempt limit 1
    ) above left join ci_workflow_runs stub on stub.run_id = newest.run_id and stub.run_attempt = k.attempt
    where stub.run_id is null or stub.stub
    union all
    -- 8: a completed Actions suite whose run is missing.
    select 'workflow_run', n.run_id, '', s.repo, s.head_sha, s.check_suite_id, 0, 8,
        coalesce(greatest(s.last_delivery_at, s.ok_read_at), s.first_stored_at),
        stub.read_at, stub.read_status, coalesce(stub.gone, false), true, 1
    from suites s join suite_facts f on f.id = s.check_suite_id cross join lateral (
        select substring(r.html_url from '/actions/runs/([0-9]+)')::bigint as run_id
        from ci_check_runs r where r.check_suite_id = s.check_suite_id and not r.stub and r.html_url ~ '/actions/runs/[0-9]+'
        order by r.check_run_id limit 1
    ) n left join ci_workflow_runs stub on stub.run_id = n.run_id and stub.run_attempt = 0 and stub.stub
    where f.present and s.app_id = 15368 and s.status = 'completed' and not f.has_workflow
    union all
    -- 9: the quiet-head fallback. Membership and the quiet clock are checked at selection.
    select 'check_run', r.check_run_id, '', r.repo, r.head_sha, r.check_suite_id, 0, 9,
        coalesce(r.last_delivery_at, r.first_delivery_at, r.first_stored_at), r.read_at, r.read_status,
        r.gone, coalesce(r.app_id, 0) in (0, 15368), 1
    from runs r left join suite_facts f on f.id = r.check_suite_id
    where not r.stub and r.status <> 'completed' and not (r.app_id = 15368 and (
        coalesce(f.has_open, false)
        or exists (select 1 from ci_workflow_jobs j where j.job_id = r.check_run_id and j.status <> 'completed')))
    union all
    select 'workflow_run', w.run_id, '', w.repo, w.head_sha, w.check_suite_id, w.run_attempt, 9,
        coalesce(w.last_delivery_at, w.first_delivery_at, w.first_stored_at), w.read_at, w.read_status,
        w.gone, true, 1 from attempts w where not w.stub and w.status <> 'completed'
    union all
    select 'check_suite', n.suite_id, '', n.repo, n.head_sha, n.suite_id, 0, 9,
        coalesce(f.last_delivery_at, n.named_at), f.read_at, f.read_status, coalesce(f.gone, false), true, 1
    from named_suites n join suite_facts f on f.id = n.suite_id
    where not f.present
    union all
    -- 10: the suite proves its newest workflow run has completed, on any head.
    select 'workflow_run', w.run_id, '', w.repo, w.head_sha, f.id, w.run_attempt, 10,
        f.proof_at, w.read_at, w.read_status, w.gone, coalesce(f.app_id, 0) in (0, 15368), 1
    from attempts w join suite_facts f on f.id = w.check_suite_id
    where not w.stub and w.status <> 'completed' and f.current_completion
        and f.completed_attempt = w.run_attempt and w.run_attempt = f.newest
)
select n.kind, n.object_id, n.object_name, n.repo, n.head_sha, n.suite_id, n.attempt, n.need, n.origin,
    d.at, n.read_at, n.read_status, n.can_hold,
    case when n.read_at >= n.origin then n.origin + interval '24 hours' end, n.requests
from needs n left join last_deliveries d on d.repo = lower(n.repo) and d.head_sha = n.head_sha
where not n.gone and n.origin is not null
$$;

create table ci_repair_dirty (
    id bigint generated always as identity primary key,
    xact xid8 not null default pg_current_xact_id(),
    repo_lower text not null,
    head_sha text not null,
    unique (xact, repo_lower, head_sha)
);
create index ci_repair_dirty_head on ci_repair_dirty (repo_lower, head_sha);

-- A refreshed head can have no reasons. Record its refresh independently of its
-- rows, and let only the refreshing transaction use this proof.
create table ci_repair_frontier_refreshed (
    repo_lower text not null,
    head_sha text not null,
    xact xid8 not null,
    primary key (repo_lower, head_sha)
);

create function ci_repair_frontier_head_ready(p_repo text, p_sha text) returns boolean language sql stable as $$
    select not exists (select 1 from ci_repair_dirty d where (d.repo_lower, d.head_sha) = (p_repo, p_sha))
        or exists (select 1 from ci_repair_frontier_refreshed r
            where (r.repo_lower, r.head_sha) = (p_repo, p_sha) and r.xact = pg_current_xact_id_if_assigned())
$$;

-- Each statement marks the old as well as the new head. A pull request's row changes
-- the membership of its former heads, even when none of their rows were written.
create function ci_repair_frontier_mark() returns trigger language plpgsql as $$
begin
    if tg_op <> 'INSERT' then
        insert into ci_repair_dirty (repo_lower, head_sha)
            select distinct lower(r.repo), r.head_sha from frontier_old r on conflict do nothing;
        if tg_table_name = 'pull_request_heads' then
            insert into ci_repair_dirty (repo_lower, head_sha)
                select distinct lower(f.repo), f.head_sha from frontier_old r
                join pull_request_former_heads f on f.repo = r.repo and f.number = r.number on conflict do nothing;
        end if;
    end if;
    if tg_op <> 'DELETE' then
        insert into ci_repair_dirty (repo_lower, head_sha)
            select distinct lower(r.repo), r.head_sha from frontier_new r on conflict do nothing;
        if tg_table_name = 'pull_request_heads' then
            insert into ci_repair_dirty (repo_lower, head_sha)
                select distinct lower(f.repo), f.head_sha from frontier_new r
                join pull_request_former_heads f on f.repo = r.repo and f.number = r.number on conflict do nothing;
        end if;
    end if;
    return null;
end
$$;

do $$
declare
    t text;
begin
    foreach t in array array['ci_check_runs', 'ci_check_suites', 'ci_workflow_runs', 'ci_workflow_jobs',
        'ci_commit_statuses', 'pull_request_heads', 'pull_request_former_heads'] loop
        execute format('create trigger ci_repair_frontier_insert after insert on %I
            referencing new table as frontier_new for each statement execute function ci_repair_frontier_mark()', t);
        execute format('create trigger ci_repair_frontier_update after update on %I
            referencing old table as frontier_old new table as frontier_new
            for each statement execute function ci_repair_frontier_mark()', t);
        execute format('create trigger ci_repair_frontier_delete after delete on %I
            referencing old table as frontier_old for each statement execute function ci_repair_frontier_mark()', t);
    end loop;
end
$$;

-- Backfill uses the same queue as ongoing updates; no scan of the old view is needed here.
insert into ci_repair_dirty (repo_lower, head_sha)
select distinct lower(repo), head_sha from (
    select repo, head_sha from ci_check_runs
    union all select repo, head_sha from ci_check_suites
    union all select repo, head_sha from ci_workflow_runs
    union all select repo, head_sha from ci_workflow_jobs
    union all select repo, head_sha from ci_commit_statuses
) stored;

create table ci_repair_frontier as select * from ci_repair_needs with no data;
alter table ci_repair_frontier
    add column id bigint generated always as identity primary key,
    add column repo_lower text generated always as (lower(repo)) stored,
    add column object_head text generated always as (case when kind = 'status' then head_sha else '' end) stored,
    add column sort_key text collate "C" generated always as (
        '{' || kind || ' ' || lower(repo) || ' ' || case when kind = 'status' then head_sha else '' end
        || ' ' || object_id::text || ' ' || attempt::text || ' ' || object_name || '}') stored,
    add column retry boolean not null,
    add column due timestamptz not null,
    add column ready_at timestamptz not null,
    add column live boolean not null;

create index ci_repair_frontier_head on ci_repair_frontier (repo_lower, head_sha);
-- Live indexes contain no expired history. The full history is still available for gauge,
-- log and check-state debt, and for a clock that moves back past an expiry boundary.
create index ci_repair_frontier_page on ci_repair_frontier (retry, due, need, sort_key, id) include (ready_at) where live;
create index ci_repair_frontier_ready on ci_repair_frontier (ready_at) where live;
create index ci_repair_frontier_object on ci_repair_frontier
    (kind, repo_lower, object_head, object_id, attempt, object_name, due, need, id) where live;
create index ci_repair_frontier_quiet on ci_repair_frontier
    (repo_lower, head_sha, can_hold desc, retry, due, sort_key, id) where live and need = 9;
create index ci_repair_frontier_expire on ci_repair_frontier (gave_up_at) where live and gave_up_at is not null;
create index ci_repair_frontier_history on ci_repair_frontier (gave_up_at) where not live;

create table ci_repair_frontier_waits (
    singleton boolean primary key default true check (singleton),
    w bigint not null,
    g bigint not null,
    g_job bigint not null,
    longest bigint not null
);

create function ci_repair_frontier_due(need integer, origin timestamptz, read_at timestamptz,
    w bigint, g bigint, g_job bigint, longest bigint) returns timestamptz language sql immutable as $$
    select case when read_at is null or read_at < origin then
        origin + case need when 4 then interval '0' when 5 then interval '0'
            when 6 then g_job * interval '1 microsecond'
            when 9 then (g + w) * interval '1 microsecond'
            else g * interval '1 microsecond' end
        else read_at + least(greatest(w * interval '1 microsecond', read_at - origin), longest * interval '1 microsecond') end
$$;

create function ci_repair_frontier_member(p_need integer, p_repo text, p_sha text) returns boolean language sql stable as $$
    select case when p_need = 10 then true when p_need = 9 then
        (member.current_head or exists (select 1 from ci_workflow_runs w
            where lower(w.repo) = p_repo and w.head_sha = p_sha and not w.stub
                and (w.event = 'merge_group' or (w.event = 'push' and w.on_default_branch))
                and w.first_stored_at > now() - interval '30 days')) and not member.former_head
        else member.current_head or member.former_head end
    from (select
        exists (select 1 from pull_request_heads h where lower(h.repo) = p_repo and h.head_sha = p_sha
            and (h.state = 'open' or (h.state = 'merged' and coalesce(h.merged_at, h.event_at) > now() - interval '30 days'))) as current_head,
        exists (select 1 from pull_request_former_heads f join pull_request_heads h using (repo, number)
            where lower(f.repo) = p_repo and f.head_sha = p_sha and h.state = 'open') as former_head
    ) member
$$;

-- Keep arbitration on each reason (including its origin), not the deduplicated object.
create function ci_repair_frontier_eligible(n ci_repair_frontier, p_cutoff timestamptz,
    p_now timestamptz, p_receipt_cutoff timestamptz) returns boolean language sql stable as $$
    select n.live and n.ready_at <= p_cutoff and (n.gave_up_at is null or n.gave_up_at > p_now)
        and ci_repair_frontier_member(n.need, n.repo_lower, n.head_sha)
        and ci_repair_frontier_head_ready(n.repo_lower, n.head_sha)
        and not exists (select 1 from ci_receipt_debts r
            where r.repo = n.repo_lower and r.head_sha = n.head_sha and r.kind = n.kind
                and r.object_id = n.object_id and r.context = n.object_name and r.attempt = n.attempt
                and n.origin <= r.received_at and (r.claimed_through >= r.raw_seq or
                    r.received_at <= p_receipt_cutoff and r.stream_epoch =
                        (select stream_epoch from ci_event_positions where durable = 'dispatch-ci' and worker = 0)
                    and exists (select 1 from ci_receipt_uncovered u where
                        (u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch, u.delivery_guid) =
                        (r.repo, r.head_sha, r.kind, r.object_id, r.context, r.attempt, r.stream_epoch, r.delivery_guid))))
$$;

create function ci_repair_frontier_object_wins(n ci_repair_frontier, p_cutoff timestamptz,
    p_now timestamptz, p_receipt_cutoff timestamptz) returns boolean language sql stable as $$
    select not exists (select 1 from ci_repair_frontier x
        where x.live and x.ready_at <= p_cutoff and
            (x.kind, x.repo_lower, x.object_head, x.object_id, x.attempt, x.object_name) =
            (n.kind, n.repo_lower, n.object_head, n.object_id, n.attempt, n.object_name)
            and (x.due, x.need, x.id) < (n.due, n.need, n.id)
            and ci_repair_frontier_eligible(x, p_cutoff, p_now, p_receipt_cutoff))
$$;

-- Exact backlog for a snapshot, never part of the bounded first-send path.
create function ci_repair_frontier_counts(p_cutoff timestamptz, p_now timestamptz, p_receipt_cutoff timestamptz)
returns table (need integer, due_count bigint) language sql stable as $$
    select k.need, coalesce(c.due_count, 0) from generate_series(1, 10) k(need)
    left join (select n.need, count(*) as due_count from ci_repair_frontier n
        where n.live and n.ready_at <= p_cutoff and ci_repair_frontier_eligible(n, p_cutoff, p_now, p_receipt_cutoff)
        group by n.need) c using (need) order by k.need
$$;

-- Keep waiting and active indexes current. Recompute ready times only when configuration
-- changes; normal passes range over the expiry indexes and do not walk retained history.
create function ci_repair_frontier_configure(p_w bigint, p_g bigint, p_g_job bigint, p_longest bigint, p_now timestamptz)
returns void language plpgsql as $$
begin
    insert into ci_repair_frontier_waits as c (w, g, g_job, longest) values (p_w, p_g, p_g_job, p_longest)
    on conflict (singleton) do update set (w, g, g_job, longest) = (excluded.w, excluded.g, excluded.g_job, excluded.longest)
        where (c.w, c.g, c.g_job, c.longest) is distinct from (excluded.w, excluded.g, excluded.g_job, excluded.longest);
    if found then
        update ci_repair_frontier n set due = d.due, ready_at = greatest(d.due,
            case when d.need = 9 then d.head_last_delivery_at + p_w * interval '1 microsecond' end)
        from (select id, need, head_last_delivery_at,
            ci_repair_frontier_due(need, origin, read_at, p_w, p_g, p_g_job, p_longest) as due
            from ci_repair_frontier) d where d.id = n.id;
    end if;
    update ci_repair_frontier set live = false where live and gave_up_at <= p_now;
    update ci_repair_frontier set live = true where not live and gave_up_at > p_now;
end
$$;

-- Consume a contiguous prefix of the exact visible IDs. The distinct-head cap
-- bounds the cold projection independently of the mark budget: 8,192 heads leaves
-- room for the measured 2,000-head active cohort, and a hot one-head prefix still
-- spends the whole mark budget. Later transactions resume at the remaining IDs.
create function ci_repair_frontier_refresh(p_limit integer, p_now timestamptz) returns bigint language plpgsql as $$
declare
    repos text[];
    heads text[];
    marks bigint;
begin
    with picked as materialized (select id, repo_lower, head_sha from ci_repair_dirty order by id limit p_limit),
    fence as (
        select min(first_id) as stop_before from (
            select min(id) as first_id from picked group by repo_lower, head_sha
            order by first_id offset 8192 limit 1
        ) h
    ),
    consumed as (
        delete from ci_repair_dirty d using picked p cross join fence f
            where d.id = p.id and (f.stop_before is null or p.id < f.stop_before)
            returning d.repo_lower, d.head_sha
    ), keyed as (select repo_lower, head_sha, count(*) as n from consumed group by repo_lower, head_sha)
    select array_agg(k.repo_lower order by k.repo_lower, k.head_sha),
        array_agg(k.head_sha order by k.repo_lower, k.head_sha), coalesce(sum(k.n), 0)
    into repos, heads, marks from keyed k;
    if marks = 0 then
        return 0;
    end if;

    delete from ci_repair_frontier n using unnest(repos, heads) as k(repo, sha)
        where n.repo_lower = k.repo and n.head_sha = k.sha;
    insert into ci_repair_frontier
        (kind, object_id, object_name, repo, head_sha, suite_id, attempt, need, origin,
        head_last_delivery_at, read_at, read_status, can_hold, gave_up_at, requests, retry, due, ready_at, live)
    select n.kind, n.object_id, n.object_name, n.repo, n.head_sha, n.suite_id, n.attempt, n.need, n.origin,
        n.head_last_delivery_at, n.read_at, n.read_status, n.can_hold, n.gave_up_at, n.requests,
        coalesce(n.read_at >= n.origin, false), d.due,
        greatest(d.due, case when n.need = 9 then n.head_last_delivery_at + c.w * interval '1 microsecond' end),
        n.gave_up_at is null or n.gave_up_at > p_now
    from ci_repair_frontier_project(repos, heads) n cross join ci_repair_frontier_waits c
    cross join lateral (select ci_repair_frontier_due(n.need, n.origin, n.read_at, c.w, c.g, c.g_job, c.longest) as due) d;
    insert into ci_repair_frontier_refreshed (repo_lower, head_sha, xact)
        select k.repo, k.sha, pg_current_xact_id() from unnest(repos, heads) as k(repo, sha)
        on conflict (repo_lower, head_sha) do update set xact = excluded.xact;
    return marks;
end
$$;
