-- 20270101233007_ci_repair_needs_fork_heads.up.sql
--
-- ci_repair_needs as 20261230123000_ci_repair_gap_reads made it (need 12, and the named columns of
-- held_runs, held_suites and held_attempts), with the arms of a fork's head (INFRA-3663). A pull
-- request of a fork's parent is keyed under the parent while its head is the fork's commit
-- (pull_request_heads.head_repo, 20270101233006, or read_via on a row the release before wrote), so
-- the fork's record at that head was never listed. askable and quiet_heads each list both keys of a
-- head from one scan of pull_request_heads, unnest(array[lower(h.repo), lower(coalesce(nullif(
-- h.head_repo, ''), nullif(h.read_via, ''), h.repo))]), and the union keeps one row where the two
-- keys are the same. The second key is the body of pull_request_head_repository (20270101233006)
-- written out, so a change of that function must change this view too: the planner expands each
-- call of a function again at each use of a CTE. A reader's head_sha filter still goes into each
-- arm, so one head's read finds its rows by pull_request_heads_commit and
-- pull_request_former_heads_head. quiet_heads reads its unnest through a subquery of its own: a
-- set-returning function in one arm of a union keeps a filter on that column out of every arm, and
-- its ci_workflow_runs arm, which has no index on head_sha alone, would then read every merge-group
-- and default-branch run of 30 days. The CTEs stay not materialized: a materialized CTE takes no head
-- filter, so one head's read would read every open head. quiet_heads' former-heads test names a
-- former head through its row's head repository too. Need 12 reads the rows that 20261230123000
-- reads.
--
-- The rows of the needs 1 to 9 are the view ci_repair_head_need_rows. ci_repair_head_needs puts the
-- final select over them, and ci_repair_needs puts the same final select over them and the needs 10
-- and 12, which a pass reads whole. A look at a group of commits (look,
-- internal/dispatch/cievents/repair_looks.go) reads ci_repair_head_needs. When it read
-- ci_repair_needs (need not in (10, 12)), the planner expanded the arms of the needs 10 and 12
-- before it found them empty, and with the keys of a fork's head the look planned and ran about 1.3
-- ms longer than main's (23.2 against 21.8 ms). Under load its 300 ms bound then failed more often
-- than main's (TestASlowReadOfTheNeedsStopsNothingElseInAPass, 80 of 840 passes against 59). Now it
-- plans and runs in less time than main's (16.0 against 17.4 ms, and 13.5 against 16.3 ms with
-- 2,000 pull requests). A view of the needs 1 to 9 that ci_repair_needs read whole made each other
-- reader plan the final select, with its five scalar subqueries, twice: the read of one head took
-- 13.8 ms against main's 11.9. Each need's number is a constant in front of its arm (select N, n.*
-- from needN n), so a reader that asks for some needs (need 12 for the gap reads, 10 and 12 for the
-- read of all commits) gets no scan plan for the other arms. The rules of the looks (lookRules)
-- hash the text that they reach from ci_repair_needs, which names ci_repair_head_need_rows but not
-- ci_repair_head_needs, so TestCIRepairHeadNeedsIsTheFinalSelectOfCIRepairNeeds keeps the two final
-- selects the same.
--
-- Its number is above every migration of the set it was merged into: the runner applies each file a
-- database has not recorded in version order (pgmigrate.PlanRun), so a file numbered below
-- 20261230123000 that replaced the view would run after it on a database that recorded it, and
-- need 12 would be lost. Its own migration: a reader of ci_repair_needs locks the view and then
-- pull_request_heads, and 20270101233006 locks the table first, so one migration that did both could
-- close a lock cycle.
--
-- The view keeps its columns in their order, so the release before, which reads it, reads it
-- unchanged. ci_repair_head_needs has the same columns, and dispatch_reader may read each column of
-- the two new views, as it may read those of ci_repair_needs. Its rows are those of 20261230123000
-- and the rows of a fork's head, less the need-9 rows of a quiet head that is a former head of an
-- open pull request through that pull request's head repository. Rolling back past this migration
-- is an image rollback (internal/dispatch/store/README.md, "Rolling releases"). Its down file puts
-- back the view of 20261230123000 and drops the two new views. Views alone, so no row is rewritten.
--
-- The change waits for the open reads of the view, and later reads wait behind it, so a try gives up
-- after three seconds and the runner tries again.
set local lock_timeout = '3s';

create or replace view ci_repair_head_need_rows (need, kind, object_id, object_name, repo, head_sha,
    suite_id, attempt, origin, read_at, read_status, gone, can_hold, requests) with (security_invoker = on) as
with askable as not materialized (
    select unnest(array[lower(h.repo), lower(coalesce(nullif(h.head_repo, ''), nullif(h.read_via, ''), h.repo))]) as repo, h.head_sha
    from pull_request_heads h
    where h.state = 'open'
        or (h.state = 'merged' and coalesce(h.merged_at, h.event_at) > now() - interval '30 days')
    union
    select unnest(array[lower(f.repo), lower(coalesce(nullif(h.head_repo, ''), nullif(h.read_via, ''), h.repo))]), f.head_sha
    from pull_request_former_heads f
    join pull_request_heads h on h.repo = f.repo and h.number = f.number and h.state = 'open'
),
quiet_heads as not materialized (
    select q.repo, q.head_sha from (
        select k.repo, k.head_sha from (
            select unnest(array[lower(h.repo), lower(coalesce(nullif(h.head_repo, ''), nullif(h.read_via, ''), h.repo))]) as repo, h.head_sha
            from pull_request_heads h
            where h.state = 'open'
                or (h.state = 'merged' and coalesce(h.merged_at, h.event_at) > now() - interval '30 days')
        ) k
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
        where (lower(f.repo) = q.repo or lower(coalesce(nullif(h.head_repo, ''), nullif(h.read_via, ''), h.repo)) = q.repo) and f.head_sha = q.head_sha)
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
        r.head_sha, r.check_suite_id as suite_id, 0 as attempt, p.origin, r.read_at,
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
    select 'check_suite'::text, n.suite_id, ''::text, n.repo, n.head_sha, n.suite_id, 0,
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
        greatest(ci_suite_newest_attempt(s.check_suite_id), 1),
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
    select 'check_run'::text, r.check_run_id, ''::text, r.repo, r.head_sha, r.check_suite_id, 0,
        r.unresolved_at, r.read_at, r.read_status, r.gone, coalesce(r.app_id, 0) in (0, 15368), 1
    from held_runs r
    where not r.stub and r.unresolved and r.unresolved_at is not null
),
-- 5: a run, suite or status context stored from a marker and not read since. Origin: the object's
-- newest delivery, the marker or a later one.
need5 as (
    select 'check_run'::text, r.check_run_id, ''::text, r.repo, r.head_sha, coalesce(r.check_suite_id, 0), 0,
        coalesce(r.last_delivery_at, r.first_stored_at), r.read_at, r.read_status, r.gone,
        coalesce(r.app_id, 0) in (0, 15368), 1
    from held_runs r
    where not r.stub and r.body_omitted
    union all
    select 'check_suite'::text, s.check_suite_id, ''::text, s.repo, s.head_sha, s.check_suite_id, 0,
        coalesce(s.last_delivery_at, s.first_stored_at), s.read_at, s.read_status, s.gone,
        coalesce(s.app_id, 0) in (0, 15368), 1
    from held_suites s
    where s.body_omitted
    union all
    select 'status'::text, 0::bigint, c.context, c.repo, c.head_sha, 0::bigint, 0,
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
            where w.run_id = j.run_id and w.run_attempt = j.run_attempt and not w.stub), 0), 0,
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
        coalesce(above.check_suite_id, 0), k.attempt, above.at, stub.read_at, stub.read_status,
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
    select 'workflow_run'::text, n.run_id, ''::text, s.repo, s.head_sha, s.check_suite_id, 0,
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
    select 'check_run'::text, r.check_run_id, ''::text, r.repo, r.head_sha, r.check_suite_id, 0,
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
    select 'workflow_run'::text, w.run_id, ''::text, w.repo, w.head_sha, w.check_suite_id, w.run_attempt,
        coalesce(w.last_delivery_at, w.first_delivery_at, w.first_stored_at), w.read_at, w.read_status, w.gone, true, 1
    from quiet_heads q
    join ci_workflow_runs w on lower(w.repo) = q.repo and w.head_sha = q.head_sha
    where not w.stub and w.status <> 'completed'
    union all
    select 'check_suite'::text, n.suite_id, ''::text, n.repo, n.head_sha, n.suite_id, 0,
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
)
select 1, n.* from need1 n
union all select 2, n.* from need2 n
union all select 3, n.* from need3 n
union all select 4, n.* from need4 n
union all select 5, n.* from need5 n
union all select 6, n.* from need6 n
union all select 7, n.* from need7 n
union all select 8, n.* from need8 n
union all select 9, n.* from need9 n;

create or replace view ci_repair_head_needs with (security_invoker = on) as
select n.kind, n.object_id, n.object_name, n.repo, n.head_sha, n.suite_id, n.attempt, n.need, n.origin,
    head.last_delivery_at as head_last_delivery_at, n.read_at, n.read_status, n.can_hold,
    case when n.read_at >= n.origin then n.origin + interval '24 hours' end as gave_up_at, n.requests
from ci_repair_head_need_rows n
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

create or replace view ci_repair_needs with (security_invoker = on) as
with
-- 10: a suite's newest attempt held not completed while the suite's current completion is that
-- attempt's, at any head. Origin: the completion's proof time.
need10 as (
    select 'workflow_run'::text, w.run_id, ''::text, w.repo, w.head_sha, s.check_suite_id, w.run_attempt,
        coalesce(greatest(s.last_delivery_at, s.ok_read_at), s.first_stored_at),
        w.read_at, w.read_status, w.gone, coalesce(s.app_id, 0) in (0, 15368), 1
    from ci_workflow_runs w
    join ci_check_suites s on s.check_suite_id = w.check_suite_id and not s.stub
    where not w.stub and w.status <> 'completed' and s.status = 'completed'
        and s.completed_attempt = w.run_attempt
        and w.run_attempt = ci_suite_newest_attempt(s.check_suite_id)
        and ci_suite_current(s.check_suite_id, s.updated_at, s.completed_attempt)
),
-- 12: a status that the newest recorded gap of the lane holds at an open pull request's current head:
-- nothing proved it since that gap ended. The number 11 is the loss recovery's, which reads a context
-- that an uncovered receipt names, so such a context is none of this need's. Origin: the end of the
-- gap, or the start of the reads after it where that is later.
need12 as (
    select 'status'::text, 0::bigint, c.context, c.repo, c.head_sha, 0::bigint, 0,
        greatest(gap.gap_to, gap.reads_started_at), c.read_at, c.read_status, false, false, 1
    from (
        select g.gap_to, g.reads_started_at from ci_event_gaps g order by g.gap_to desc, g.id desc limit 1
    ) gap
    cross join (select distinct lower(h.repo) as repo, h.head_sha from pull_request_heads h where h.state = 'open') o
    join ci_commit_statuses c on lower(c.repo) = o.repo and c.head_sha = o.head_sha
    where c.state is not null
        and coalesce(ci_status_proved_at(c.newer_at, c.status_read_at, true) < gap.gap_to, true)
        and not exists (select 1 from ci_receipt_uncovered u
            where u.repo = lower(c.repo) and u.head_sha = c.head_sha and u.kind = 'status' and u.context = c.context)
),
needs (need, kind, object_id, object_name, repo, head_sha, suite_id, attempt, origin, read_at, read_status,
    gone, can_hold, requests) as (
    select r.* from ci_repair_head_need_rows r
    union all select 10, n.* from need10 n
    union all select 12, n.* from need12 n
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

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (need, kind, object_id, object_name, repo, head_sha, suite_id, attempt, origin, read_at, read_status,
      gone, can_hold, requests) on public.ci_repair_head_need_rows to dispatch_reader;
    grant select (kind, object_id, object_name, repo, head_sha, suite_id, attempt, need, origin, head_last_delivery_at,
      read_at, read_status, can_hold, gave_up_at, requests) on public.ci_repair_head_needs to dispatch_reader;
  end if;
end
$$;
