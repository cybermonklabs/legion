-- One rule says when a status is good again after a gap of the CI lane, and the record
-- (cievents.ReadHeads), the merge window (ci_window_evidence_current) and the repair's need 12
-- (ci_repair_needs) all ask it.
--
-- 20261228151437_ci_lane_gap_cover and 20261230050800_ci_status_gap_proof each brought a rule of its
-- own and a ci_window_evidence_current, and a database can have run either of them first. This
-- migration sets each object that both sides write, so every database ends with the same ones:
-- ci_window_evidence_current, ci_repair_needs and ci_receipt_uncovered, whose option security_invoker
-- the earlier text of 20261230065626_ci_receipt_settlements took away.
--
-- Functions and views alone, so no row is rewritten. A release that asks one of the two older rules
-- reads the same columns, so it serves beside this one.
--
-- The change waits for the open reads of the views, and later reads wait behind it, so a try gives up
-- after three seconds and the runner tries again.
set local lock_timeout = '3s';

-- When a status was last proved against a gap: the earlier of what the two rules answer. Null for
-- never, where either rule has no answer; least() alone would take the other one's.
create function ci_status_gap_proved_at(s ci_commit_statuses, p_open boolean)
returns timestamptz language sql immutable as $$
    select case when ci_status_known_at(s) is not null and ci_status_proved_at(s.newer_at, s.status_read_at, p_open) is not null
        then least(ci_status_known_at(s), ci_status_proved_at(s.newer_at, s.status_read_at, p_open)) end
$$;

-- A stored view says which gap it was made under. Where the gap is another one now, later or earlier
-- (a loss range can come to cover it), a status proved between the two is held in one of them and not
-- in the other, and a status that was never proved is held wherever there is a gap. A view that shows
-- a status that the gap holds, or that a release with another rule made (lane_gap_rule), is refused
-- too.
create or replace function ci_window_evidence_current(p_repo text, p_head text, p_view jsonb)
returns boolean language sql stable as $$
    select coalesce(
        (p_view #>> '{evidence,generation}')::bigint = e.generation
        and (p_view #>> '{evidence,repository_id}')::bigint = e.repository_id
        and (p_view #>> '{evidence,lane_generation}')::bigint = e.lane_generation
        and coalesce((
            select p.stream_epoch from ci_event_positions p
            where p.durable in ('dispatch-ci-copies', 'dispatch-ci') and p.worker = 0
            order by (p.durable = 'dispatch-ci-copies') desc limit 1
        ), 0) <= coalesce((p_view ->> 'stream_epoch')::bigint, 0)
        and not exists (
            select from (
                select s.context, coalesce(ci_status_gap_proved_at(s, exists (
                        select from pull_request_heads h
                        where lower(h.repo) = lower(p_repo) and h.head_sha = p_head and h.state = 'open')), '-infinity') as proved_at,
                    coalesce((p_view #>> '{evidence,gap_to}')::timestamptz, '-infinity') as seen_gap,
                    coalesce(e.gap_to, '-infinity') as gap
                from ci_commit_statuses s where lower(s.repo) = lower(p_repo) and s.head_sha = p_head) s
            where s.proved_at >= least(s.seen_gap, s.gap) and s.proved_at < greatest(s.seen_gap, s.gap)
                or s.proved_at < s.gap and (coalesce(p_view #>> '{evidence,lane_gap_rule}' <> 'known_at', true)
                    or (p_view -> 'passed') ? s.context or (p_view -> 'failed') ? s.context or (p_view -> 'running') ? s.context))
        and not exists (select from ci_receipt_uncovered d where d.repo = lower(p_repo) and d.head_sha = p_head),
        false)
    from ci_window_evidence_stamp(p_repo, p_head) e
$$;

alter view ci_receipt_uncovered set (security_invoker = on);

create or replace view ci_repair_needs with (security_invoker = on) as
with askable as not materialized (
    select lower(h.repo) as repo, h.head_sha
    from pull_request_heads h
    where h.state = 'open'
        or (h.state = 'merged' and coalesce(h.merged_at, h.event_at) > now() - interval '30 days')
    union
    select lower(f.repo), f.head_sha
    from pull_request_former_heads f
    join pull_request_heads h on h.repo = f.repo and h.number = f.number and h.state = 'open'
),
quiet_heads as not materialized (
    select q.repo, q.head_sha from (
        select lower(h.repo) as repo, h.head_sha
        from pull_request_heads h
        where h.state = 'open'
            or (h.state = 'merged' and coalesce(h.merged_at, h.event_at) > now() - interval '30 days')
        union
        select lower(w.repo), w.head_sha
        from ci_workflow_runs w
        where (w.event = 'merge_group' or w.on_default_branch)
            and (w.event = 'merge_group' or w.event = 'push')
            and w.first_stored_at > now() - interval '30 days'
            and not w.stub
    ) q
    where not exists (
        select 1 from pull_request_former_heads f
        join pull_request_heads h on h.repo = f.repo and h.number = f.number and h.state = 'open'
        where lower(f.repo) = q.repo and f.head_sha = q.head_sha)
),
held_runs as not materialized (
    select r.check_run_id, r.repository_id, r.repo, r.head_sha, r.name, r.app_id, r.app_slug,
        r.check_suite_id, r.status, r.conclusion, r.started_at, r.completed_at, r.html_url,
        r.output_title, r.output_summary, r.unresolved, r.unresolved_at, r.body_omitted, r.gone,
        r.first_stored_at, r.first_delivery_at, r.last_delivery_at, r.last_message_at, r.read_at,
        r.read_status, r.read_phase, r.read_boundary, r.read_boundary_epoch, r.read_boundary_at,
        r.stream_seq, r.stream_epoch, r.delivery, r.listed_attempt, r.stub
    from askable a
    join ci_check_runs r on lower(r.repo) = a.repo and r.head_sha = a.head_sha
),
-- A completed object's proof time is the newest delivery or 200 answer that holds it
-- (last_delivery_at, ok_read_at), else the message that stored it first. A failed read moves
-- read_at and read_status alone, so it never moves the proof time.
-- 1: a run not completed while its suite's current completion, or its suite's newest attempt's,
-- was stored by a message published after the run's first time. Origin: the earliest such proof.
need1 as (
    select 'check_run'::text as kind, r.check_run_id as object_id, ''::text as object_name, r.repo,
        r.head_sha, r.check_suite_id as suite_id, 0 as attempt, 1 as need, p.origin, r.read_at,
        r.read_status, r.gone, coalesce(r.app_id, 0) in (0, 15368) as can_hold, 1 as requests
    from held_runs r
    cross join lateral (
        select min(proof.at) as origin from (
            select coalesce(greatest(s.last_delivery_at, s.ok_read_at),
                s.first_stored_at) as at
            from ci_check_suites s
            where s.check_suite_id = r.check_suite_id and not s.stub and s.status = 'completed'
                and ci_suite_current(s.check_suite_id, s.updated_at, s.completed_attempt)
            union all
            select coalesce(greatest(w.last_delivery_at, w.ok_read_at),
                w.first_stored_at)
            from ci_workflow_runs w
            where w.check_suite_id = r.check_suite_id and not w.stub and w.status = 'completed'
                and w.run_attempt = ci_suite_newest_attempt(r.check_suite_id)
        ) proof
        where proof.at > coalesce(r.first_delivery_at, r.first_stored_at)
    ) p
    where not r.stub and r.status <> 'completed' and p.origin is not null
),
-- The GitHub Actions suites a held run names, with the suite's row or stub where the record holds
-- one.
named_suites as not materialized (
    select distinct on (r.repo, r.head_sha, r.check_suite_id) r.check_suite_id as suite_id, r.repo, r.head_sha,
        coalesce(r.first_delivery_at, r.first_stored_at) as named_at
    from held_runs r
    where not r.stub and r.app_id = 15368 and r.check_suite_id <> 0
    order by r.repo, r.head_sha, r.check_suite_id, coalesce(r.first_delivery_at, r.first_stored_at)
),
-- 2: such a suite the record lacks (no row or a stub), holds not completed, or holds completed by
-- an attempt older than its newest, while its newest attempt's workflow run is stored completed.
-- Origin: that workflow run's proof time.
need2 as (
    select 'check_suite'::text, n.suite_id, ''::text, n.repo, n.head_sha, n.suite_id, 0, 2,
        coalesce(greatest(w.last_delivery_at, w.ok_read_at), w.first_stored_at),
        s.read_at, s.read_status, coalesce(s.gone, false), true, 1
    from named_suites n
    left join ci_check_suites s on s.check_suite_id = n.suite_id
    join ci_workflow_runs w on w.check_suite_id = n.suite_id and not w.stub and w.status = 'completed'
        and w.run_attempt = ci_suite_newest_attempt(n.suite_id)
    where s.check_suite_id is null or s.stub or s.status <> 'completed'
        or not ci_suite_current(s.check_suite_id, s.updated_at, s.completed_attempt)
),
held_suites as not materialized (
    select s.check_suite_id, s.repository_id, s.repo, s.head_sha, s.app_id, s.app_slug, s.status,
        s.conclusion, s.head_branch, s.latest_check_runs_count, s.lists_pull_request, s.updated_at,
        s.completed_attempt, s.body_omitted, s.gone, s.first_stored_at, s.first_delivery_at,
        s.last_delivery_at, s.last_message_at, s.read_at, s.read_status, s.read_phase, s.stream_seq,
        s.stream_epoch, s.delivery, s.stub, s.ok_read_at
    from askable a
    join ci_check_suites s on lower(s.repo) = a.repo and s.head_sha = a.head_sha
    where not s.stub
),
-- 3: a suite whose current completion is short of its runs: its newest attempt's runs, listed.
-- Origin: the completion's proof time. Its reads are the listing's answers (the listed runs' read
-- facts) and a failed page's (the suite's).
need3 as (
    select 'suite_runs'::text, s.check_suite_id, ''::text, s.repo, s.head_sha, s.check_suite_id,
        greatest(ci_suite_newest_attempt(s.check_suite_id), 1), 3,
        coalesce(greatest(s.last_delivery_at, s.ok_read_at), s.first_stored_at),
        listing.read_at, listing.read_status, s.gone, coalesce(s.app_id, 0) in (0, 15368),
        greatest(1, (s.latest_check_runs_count + 99) / 100)
    from held_suites s
    cross join lateral (
        select read.read_at, read.read_status from (
            select s.read_at, s.read_status
            union all
            select r.read_at, r.read_status from ci_check_runs r
            where r.check_suite_id = s.check_suite_id and not r.stub and r.listed_attempt is not null
        ) read
        order by read.read_at desc nulls last
        limit 1
    ) listing
    where s.status = 'completed'
        and ci_suite_current(s.check_suite_id, s.updated_at, s.completed_attempt)
        and ci_suite_short(s.check_suite_id, s.latest_check_runs_count)
),
-- 4: an unresolved run. Origin: the message that unsettled it.
need4 as (
    select 'check_run'::text, r.check_run_id, ''::text, r.repo, r.head_sha, r.check_suite_id, 0, 4,
        r.unresolved_at, r.read_at, r.read_status, r.gone, coalesce(r.app_id, 0) in (0, 15368), 1
    from held_runs r
    where not r.stub and r.unresolved and r.unresolved_at is not null
),
-- 5: a run, suite or status context stored from a marker and not read since. Origin: the object's
-- newest delivery, the marker or a later one.
need5 as (
    select 'check_run'::text, r.check_run_id, ''::text, r.repo, r.head_sha, coalesce(r.check_suite_id, 0), 0, 5,
        coalesce(r.last_delivery_at, r.first_stored_at), r.read_at, r.read_status, r.gone,
        coalesce(r.app_id, 0) in (0, 15368), 1
    from held_runs r
    where not r.stub and r.body_omitted
    union all
    select 'check_suite'::text, s.check_suite_id, ''::text, s.repo, s.head_sha, s.check_suite_id, 0, 5,
        coalesce(s.last_delivery_at, s.first_stored_at), s.read_at, s.read_status, s.gone,
        coalesce(s.app_id, 0) in (0, 15368), 1
    from held_suites s
    where s.body_omitted
    union all
    select 'status'::text, 0::bigint, c.context, c.repo, c.head_sha, 0::bigint, 0, 5,
        coalesce(c.last_delivery_at, c.first_stored_at), c.read_at, c.read_status, false, false, 1
    from askable a
    join ci_commit_statuses c on lower(c.repo) = a.repo and c.head_sha = a.head_sha
    where c.body_omitted
),
-- 6: a completed workflow job whose check run the record lacks, or holds not completed. Origin:
-- the job's newest delivery.
need6 as (
    select 'check_run'::text, j.job_id, ''::text, j.repo, j.head_sha,
        coalesce((select w.check_suite_id from ci_workflow_runs w
            where w.run_id = j.run_id and w.run_attempt = j.run_attempt and not w.stub), 0), 0, 6,
        coalesce(j.last_delivery_at, j.first_stored_at), r.read_at, r.read_status, coalesce(r.gone, false), true, 1
    from askable a
    join ci_workflow_jobs j on lower(j.repo) = a.repo and j.head_sha = a.head_sha
    left join ci_check_runs r on r.check_run_id = j.job_id
    where j.status = 'completed' and (r.check_run_id is null or r.stub or r.status <> 'completed')
),
held_attempts as not materialized (
    select w.run_id, w.run_attempt, w.check_suite_id, w.repo, w.head_sha, w.path, w.event,
        w.head_branch, w.on_default_branch, w.status, w.conclusion, w.run_started_at, w.updated_at,
        w.first_stored_at, w.first_delivery_at, w.last_delivery_at, w.last_message_at, w.read_at,
        w.read_status, w.read_phase, w.stream_seq, w.stream_epoch, w.delivery, w.stub, w.gone,
        w.ok_read_at
    from askable a
    join ci_workflow_runs w on lower(w.repo) = a.repo and w.head_sha = a.head_sha
    where not w.stub
),
-- 7: an attempt missing below the newest stored attempt of a workflow run (the newest 100 kept).
-- Origin: the first time of the nearest stored attempt above it.
need7 as (
    select 'workflow_run'::text, newest.run_id, ''::text, newest.repo, newest.head_sha,
        coalesce(above.check_suite_id, 0), k.attempt, 7, above.at, stub.read_at, stub.read_status,
        coalesce(stub.gone, false), true, 1
    from (
        select distinct on (w.repo, w.head_sha, w.run_id) w.run_id, w.repo, w.head_sha, w.run_attempt
        from held_attempts w
        order by w.repo, w.head_sha, w.run_id, w.run_attempt desc
    ) newest
    cross join lateral generate_series(greatest(1, newest.run_attempt - 99), newest.run_attempt - 1) as k (attempt)
    cross join lateral (
        select w.check_suite_id, coalesce(w.first_delivery_at, w.first_stored_at) as at
        from ci_workflow_runs w
        where w.run_id = newest.run_id and w.run_attempt > k.attempt and not w.stub
        order by w.run_attempt
        limit 1
    ) above
    left join ci_workflow_runs stub on stub.run_id = newest.run_id and stub.run_attempt = k.attempt
    where stub.run_id is null or stub.stub
),
-- 8: a completed GitHub Actions suite with no workflow run: the run its held runs' html_url names.
-- Origin: the completion's proof time. Its reads are the attempt-0 stub's.
need8 as (
    select 'workflow_run'::text, n.run_id, ''::text, s.repo, s.head_sha, s.check_suite_id, 0, 8,
        coalesce(greatest(s.last_delivery_at, s.ok_read_at), s.first_stored_at),
        stub.read_at, stub.read_status, coalesce(stub.gone, false), true, 1
    from held_suites s
    cross join lateral (
        select substring(r.html_url from '/actions/runs/([0-9]+)')::bigint as run_id
        from ci_check_runs r
        where r.check_suite_id = s.check_suite_id and not r.stub and r.html_url ~ '/actions/runs/[0-9]+'
        order by r.check_run_id
        limit 1
    ) n
    left join ci_workflow_runs stub on stub.run_id = n.run_id and stub.run_attempt = 0 and stub.stub
    where s.app_id = 15368 and s.status = 'completed'
        and not exists (select 1 from ci_workflow_runs w where w.check_suite_id = s.check_suite_id and not w.stub)
),
-- 9: the quiet-head fallback, with no later proof, at its four kinds of head: a run not
-- completed (leaving out a GitHub Actions run whose workflow run or job is held not completed), a
-- workflow-run attempt not completed, and a GitHub Actions suite the record lacks that a held run
-- names. Origin: the object's own newest delivery, else its first time.
need9 as (
    select 'check_run'::text, r.check_run_id, ''::text, r.repo, r.head_sha, r.check_suite_id, 0, 9,
        coalesce(r.last_delivery_at, r.first_delivery_at, r.first_stored_at), r.read_at, r.read_status, r.gone,
        coalesce(r.app_id, 0) in (0, 15368), 1
    from quiet_heads q
    join ci_check_runs r on lower(r.repo) = q.repo and r.head_sha = q.head_sha
    where not r.stub and r.status <> 'completed'
        and not (r.app_id = 15368 and (
            exists (select 1 from ci_workflow_runs w
                where w.check_suite_id = r.check_suite_id and not w.stub and w.status <> 'completed')
            or exists (select 1 from ci_workflow_jobs j where j.job_id = r.check_run_id and j.status <> 'completed')))
    union all
    select 'workflow_run'::text, w.run_id, ''::text, w.repo, w.head_sha, w.check_suite_id, w.run_attempt, 9,
        coalesce(w.last_delivery_at, w.first_delivery_at, w.first_stored_at), w.read_at, w.read_status, w.gone, true, 1
    from quiet_heads q
    join ci_workflow_runs w on lower(w.repo) = q.repo and w.head_sha = q.head_sha
    where not w.stub and w.status <> 'completed'
    union all
    select 'check_suite'::text, n.suite_id, ''::text, n.repo, n.head_sha, n.suite_id, 0, 9,
        coalesce(s.last_delivery_at, n.named_at), s.read_at, s.read_status,
        coalesce(s.gone, false), true, 1
    from (
        select distinct on (r.repo, r.head_sha, r.check_suite_id) r.check_suite_id as suite_id, r.repo, r.head_sha,
            coalesce(r.first_delivery_at, r.first_stored_at) as named_at
        from quiet_heads q
        join ci_check_runs r on lower(r.repo) = q.repo and r.head_sha = q.head_sha
        where not r.stub and r.app_id = 15368 and r.check_suite_id <> 0
        order by r.repo, r.head_sha, r.check_suite_id, coalesce(r.first_delivery_at, r.first_stored_at)
    ) n
    left join ci_check_suites s on s.check_suite_id = n.suite_id
    where s.check_suite_id is null or s.stub
),
-- 10: a suite's newest attempt held not completed while the suite's current completion is that
-- attempt's, at any head. Origin: the completion's proof time.
need10 as (
    select 'workflow_run'::text, w.run_id, ''::text, w.repo, w.head_sha, s.check_suite_id, w.run_attempt, 10,
        coalesce(greatest(s.last_delivery_at, s.ok_read_at), s.first_stored_at),
        w.read_at, w.read_status, w.gone, coalesce(s.app_id, 0) in (0, 15368), 1
    from ci_workflow_runs w
    join ci_check_suites s on s.check_suite_id = w.check_suite_id and not s.stub
    where not w.stub and w.status <> 'completed' and s.status = 'completed'
        and s.completed_attempt = w.run_attempt
        and w.run_attempt = ci_suite_newest_attempt(s.check_suite_id)
        and ci_suite_current(s.check_suite_id, s.updated_at, s.completed_attempt)
),
-- 12: a status that a gap of the lane holds at an open pull request's current head: nothing proved it
-- since the newest gap that no covered loss range holds ended (ci_lane_gap_to). A covered gap holds no
-- status, since its receipts name each context that it lost. The number 11 is the loss recovery's,
-- which reads a context that an uncovered receipt names, so such a context is none of this need's.
-- Origin: the end of the gap, or the start of the reads after it where that is later.
need12 as (
    select 'status'::text, 0::bigint, c.context, c.repo, c.head_sha, 0::bigint, 0, 12,
        greatest(gap.gap_to, gap.reads_started_at), c.read_at, c.read_status, false, false, 1
    from (
        select g.gap_to, g.reads_started_at from ci_event_gaps g where g.gap_to = (select ci_lane_gap_to()) order by g.id desc limit 1
    ) gap
    cross join (select distinct lower(h.repo) as repo, h.head_sha from pull_request_heads h where h.state = 'open') o
    join ci_commit_statuses c on lower(c.repo) = o.repo and c.head_sha = o.head_sha
    where c.state is not null
        and coalesce(ci_status_gap_proved_at(c, true) < gap.gap_to, true)
        and not exists (select 1 from ci_receipt_uncovered u
            where u.repo = lower(c.repo) and u.head_sha = c.head_sha and u.kind = 'status' and lower(u.context) = lower(c.context))
),
needs (kind, object_id, object_name, repo, head_sha, suite_id, attempt, need, origin, read_at, read_status,
    gone, can_hold, requests) as (
    select * from need1
    union all select * from need2
    union all select * from need3
    union all select * from need4
    union all select * from need5
    union all select * from need6
    union all select * from need7
    union all select * from need8
    union all select * from need9
    union all select * from need10
    union all select * from need12
)
select n.kind, n.object_id, n.object_name, n.repo, n.head_sha, n.suite_id, n.attempt, n.need, n.origin,
    head.last_delivery_at as head_last_delivery_at, n.read_at, n.read_status, n.can_hold,
    case when n.read_at >= n.origin then n.origin + interval '24 hours' end as gave_up_at, n.requests
from needs n
cross join lateral (
    select greatest(
        (select max(x.last_delivery_at) from ci_check_runs x where lower(x.repo) = lower(n.repo) and x.head_sha = n.head_sha),
        (select max(x.last_delivery_at) from ci_check_suites x where lower(x.repo) = lower(n.repo) and x.head_sha = n.head_sha),
        (select max(x.last_delivery_at) from ci_workflow_runs x where lower(x.repo) = lower(n.repo) and x.head_sha = n.head_sha),
        (select max(x.last_delivery_at) from ci_workflow_jobs x where lower(x.repo) = lower(n.repo) and x.head_sha = n.head_sha),
        (select max(x.last_delivery_at) from ci_commit_statuses x where lower(x.repo) = lower(n.repo) and x.head_sha = n.head_sha)
    ) as last_delivery_at
) head
where not n.gone and n.origin is not null;
