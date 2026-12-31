-- 20261231060000_ci_held_heads.up.sql
--
-- A commit that the CI record or the webhook listener holds open is read until it is whole, or the log
-- names it. What that needs of the store:
-- - ci_silent_commits holds one row for each commit whose CI messages stopped and that was judged. The
--   repair writes and deletes the rows under the fence of its lease.
-- - ci_repair_looks holds one row for each commit whose needs a pass of the repair read, with the generation,
--   the repository's id and the rules that it read by. Another pass reads the commit again only where one of
--   them changed or a need was found, because the whole view takes minutes once the tables are full. A row
--   can go at any time: the commit is then read once more.
-- - ci_head_evidence.moved_at is when the commit's generation last changed. The search for commits whose
--   messages stopped starts from it, because the newest message of each commit in the scope stands in five
--   large tables. A BRIN index, since from PostgreSQL 16 on it alone still lets a row be updated in place.
-- - ci_head_evidence.proved_at is when GitHub was asked for the answer that last showed that the record
--   knows each suite of the commit. ci_heads_unproved names the commits that a gap of the lane, one that no
--   receipt explains, can have left with an old result: none of them permits a merge.
-- - The four gap times of ci_head_evidence belong to the newest such gap, and one from before its end counts
--   as none. gap_asked_at is the first question about the commit: the repair asks for a day from there.
--   gap_ended_at is when it stopped without a proof: the commit stays held and no longer holds serve back.
--   gap_read_from and gap_read_through are both ends of the last read of all the commit's lists. The first
--   says whether the read is later than the gap, the second whether the intake has applied its answers.
-- - ci_silent_commits.compares_from is when the reads after the gap began for which the commit is compared,
--   so a later gap starts the comparison anew. ask_next says that the next question follows a whole read,
--   and so waits for the read's answers and not for its distance.
-- - The trigger ci_head_evidence_proved wakes the merge window. Neither a proof nor an end without one
--   moves the generation, so that the stored views stay good, and nothing else would tell the window that a
--   pull request may go on or that its check has to name another reason.
-- - ci_repair_outbox keeps an answer after its publish (published_at) until the intake applied it, and
--   says whether it went out a second time (published_again). The release before this one publishes each
--   row that it finds and deletes it.
-- - ci_repair_passes.held_requests holds the most requests that the repair's loop for re-runs may send,
--   counted before it sends them. It is 0 for a pass. The release before this one counts such a row as a
--   pass of its own, so beside this one it can put off a pass for up to 65 minutes.
-- - ci_repair_needs has no need 9: ci_silent_commits takes its place, and asks GitHub about a silent
--   commit before it reads one.
-- - ci_suite_current takes the end of a later attempt's own workflow run as the proof that a completion is
--   that attempt's. GitHub's check_suite deliveries name no attempt, and an earlier attempt's can come
--   late. GitHub gives a suite and its run the same second, and the two seconds leave room for one that
--   does not. The third argument is not read: the release before this one passes it.
-- - ci_receipt_uncovered leaves out a receipt of the copy stream that came before an activation whose
--   backfill is complete and read the commit. The copy stream can be made again and then counts from 1, so
--   the receipt's time says what its sequence cannot.
--
-- The release before this one serves beside it: it reads the two views and ci_suite_current by the same
-- names, columns and arguments, and its writes of ci_head_evidence set moved_at through the default and the
-- trigger. It does not know the hold after a gap.
--
-- A replaced view waits for its open reads, and later reads wait behind it, so a try gives up after three
-- seconds and the runner tries again.
set local lock_timeout = '3s';

create or replace function ci_suite_current(suite bigint, updated timestamptz, completed_attempt smallint) returns boolean
language sql stable as $$
    select case
        when n.attempt is null or n.attempt <= 1 then true
        else coalesce(n.status = 'completed' and updated >= n.ended - interval '2 seconds', false)
    end
    from (
        select max(run_attempt) as attempt, (array_agg(status order by run_attempt desc))[1] as status,
            (array_agg(updated_at order by run_attempt desc))[1] as ended
        from ci_workflow_runs where check_suite_id = suite and not stub
    ) n
$$;

create table ci_silent_commits (
    repo text not null,
    head_sha text not null,
    message_at timestamptz,
    counts_from timestamptz not null,
    stored_at timestamptz,
    held boolean not null,
    requested boolean not null default false,
    generation bigint not null,
    judged_through timestamptz not null,
    first_asked_at timestamptz,
    asked_at timestamptz,
    ended_at timestamptz,
    whole_reads smallint not null default 0,
    whole_read_at timestamptz,
    refused_status integer,
    named boolean not null default false,
    compares_from timestamptz,
    ask_next boolean not null default false,
    primary key (repo, head_sha)
);

create table ci_repair_looks (
    repo text not null,
    head_sha text not null,
    generation bigint not null,
    repository_id bigint not null,
    rules bigint not null,
    owes boolean not null,
    looked_at timestamptz not null,
    primary key (repo, head_sha)
);

alter table ci_repair_passes add column held_requests integer not null default 0;

alter table ci_repair_outbox add column published_at timestamptz,
    add column published_again boolean not null default false;

alter table ci_head_evidence add column moved_at timestamptz not null default now(),
    add column proved_at timestamptz,
    add column gap_asked_at timestamptz,
    add column gap_ended_at timestamptz,
    add column gap_read_from timestamptz,
    add column gap_read_through timestamptz;

create function ci_head_evidence_moved() returns trigger language plpgsql as $$
begin
    new.moved_at := now();
    return new;
end
$$;

create trigger ci_head_evidence_moved before update of generation on ci_head_evidence
for each row when (new.generation is distinct from old.generation) execute function ci_head_evidence_moved();

create function ci_head_evidence_proved() returns trigger language plpgsql as $$
begin
    perform pg_notify('dispatch_merge_window', '');
    return null;
end
$$;

create trigger ci_head_evidence_proved after insert or update of proved_at, gap_ended_at on ci_head_evidence
for each row when (new.proved_at is not null or new.gap_ended_at is not null) execute function ci_head_evidence_proved();

create index ci_head_evidence_moved on ci_head_evidence using brin (moved_at);

-- After a repository is renamed, the completion of a suite can be its first object under the new name.
create or replace function ci_evidence_repository_id(p_repo text) returns bigint language sql stable as $$
    select coalesce((
    select repository_id from ci_check_runs where lower(repo) = lower(p_repo) and repository_id <> 0
    order by lower(repo), head_sha limit 1
    ), (
    select repository_id from ci_check_suites where lower(repo) = lower(p_repo) and repository_id <> 0
    order by lower(repo), head_sha limit 1
    ))
$$;

-- Of the commits p_heads of one repository, those that no answer proved since the newest gap that no
-- covered loss range holds, and of which the record holds a fact that GitHub made before the end of that
-- gap or up to 5 minutes after it. One made without a time counts as made before. The gap and the
-- repository's id are read once for all commits: the merge window asks about each open one of a repository.
-- Beside each commit stand the end of the gap, whether a gap still grows, which moves that end, and whether
-- the repair stopped asking GitHub about the commit after it.
create function ci_heads_unproved(p_repo text, p_heads text[])
returns table (head_sha text, gap_to timestamptz, gap_open boolean, reads_over boolean) language sql stable as $$
    select h.sha, lane.gap_to, lane.gap_open, exists (
            select 1 from ci_head_evidence e
            where e.repo in (lower(p_repo), 'id:' || lane.repository_id) and e.head_sha = h.sha
                and e.gap_ended_at > lane.gap_to)
    from (select ci_lane_gap_to() as gap_to, ci_evidence_repository_id(p_repo) as repository_id, exists (
            select 1 from ci_event_gaps g where g.closed_at is null and g.stream_epoch = (
                select p.stream_epoch from ci_event_positions p
                where p.durable in ('dispatch-ci-copies', 'dispatch-ci') and p.worker = 0
                order by (p.durable = 'dispatch-ci-copies') desc limit 1)) as gap_open offset 0) lane
    cross join unnest(p_heads) h(sha)
    where lane.gap_to is not null
        and not exists (
            select 1 from ci_head_evidence e
            where e.repo in (lower(p_repo), 'id:' || lane.repository_id) and e.head_sha = h.sha
                and e.proved_at > lane.gap_to)
        and (exists (
                select 1 from ci_check_suites s
                where lower(s.repo) = lower(p_repo) and s.head_sha = h.sha and not s.stub
                    and coalesce(s.created_at, '-infinity') <= lane.gap_to + interval '5 minutes')
            or exists (
                select 1 from ci_workflow_runs w
                where lower(w.repo) = lower(p_repo) and w.head_sha = h.sha and not w.stub
                    and coalesce(w.run_started_at, '-infinity') <= lane.gap_to + interval '5 minutes')
            or exists (
                select 1 from ci_check_runs r
                where lower(r.repo) = lower(p_repo) and r.head_sha = h.sha and not r.stub
                    and r.check_suite_created_at <= lane.gap_to + interval '5 minutes')
            or exists (
                select 1 from ci_check_runs r
                where lower(r.repo) = lower(p_repo) and r.head_sha = h.sha and not r.stub and r.check_suite_created_at is null
                    and coalesce((select s.created_at from ci_check_suites s where s.check_suite_id = r.check_suite_id and not s.stub),
                        '-infinity') <= lane.gap_to + interval '5 minutes')
            or exists (
                select 1 from ci_commit_statuses c
                where lower(c.repo) = lower(p_repo) and c.head_sha = h.sha
                    and coalesce(c.created_at, '-infinity') <= lane.gap_to + interval '5 minutes'))
$$;

create function ci_head_unproved(p_repo text, p_head text) returns boolean language sql stable as $$
    select exists (select 1 from ci_heads_unproved(p_repo, array[p_head]))
$$;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (repo, head_sha, message_at, counts_from, stored_at, held, requested, generation, judged_through, first_asked_at,
        asked_at, ended_at, whole_reads, whole_read_at, refused_status, named, compares_from, ask_next)
      on public.ci_silent_commits to dispatch_reader;
    grant select (repo, head_sha, generation, repository_id, rules, owes, looked_at) on public.ci_repair_looks to dispatch_reader;
    grant select (held_requests) on public.ci_repair_passes to dispatch_reader;
    grant select (published_at, published_again) on public.ci_repair_outbox to dispatch_reader;
    grant select (moved_at, proved_at, gap_asked_at, gap_ended_at, gap_read_from, gap_read_through) on public.ci_head_evidence to dispatch_reader;
  end if;
end
$$;

create or replace view ci_receipt_uncovered with (security_invoker = on) as
select d.repo, d.repository_id, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.delivery_guid, d.stream_epoch,
    d.raw_seq, d.received_at, d.claimed_through, d.answered_through, d.receipt_seq, d.recovery_checked, d.raw_stream
from ci_receipt_debts d
where d.raw_seq > d.answered_through
    and not exists (
        select 1 from applied_deliveries a
        where a.delivery_id = d.delivery_guid and a.effect = 'ci_' || d.kind
            and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect))
    and not exists (
        select 1 from ci_lane_covers c join ci_lane_controls l using (generation)
        where d.raw_stream = 'ENVOY_NOTIFICATIONS'
            and c.repo = d.repo and c.head_sha = d.head_sha and l.op = 'activate'
            and (l.stream_epoch, l.stream_seq) >= (d.stream_epoch, d.raw_seq))
    and not exists (
        select 1 from ci_lane_covers c join ci_lane_controls l using (generation)
        where d.raw_stream = 'ENVOY_CI_COPIES'
            and c.repo = d.repo and c.head_sha = d.head_sha and l.op = 'activate'
            and l.backfill_completed_at is not null and d.received_at <= l.recorded_at)
    and not exists (
        select 1 from ci_receipt_settlements s
        where (s.delivery_guid, s.repo, s.head_sha, s.kind, s.object_id, s.context, s.attempt) =
            (d.delivery_guid, d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt)
            and (d.status_created_at is null or (s.status_created_at is not null
                and (s.status_created_at, nullif(s.status_id, 0)) >= (d.status_created_at, coalesce(d.status_id, 0)))))
    and not exists (
        select 1 from ci_receipt_debts o
        where (o.delivery_guid, o.repo, o.head_sha, o.kind, o.object_id, o.context, o.attempt) =
            (d.delivery_guid, d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt)
            and o.stream_epoch <> d.stream_epoch and o.raw_seq <= o.answered_through
            and (d.status_created_at is null or (o.status_created_at is not null
                and (o.status_created_at, nullif(o.status_id, 0)) >= (d.status_created_at, coalesce(d.status_id, 0)))));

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
-- 10: a suite's newest attempt held not completed while the suite's completion can be that attempt's, at
-- any head. It does not ask ci_suite_current, which waits for the end of the attempt that this read
-- brings. Origin: the completion's proof time.
need10 as (
    select 'workflow_run'::text, w.run_id, ''::text, w.repo, w.head_sha, s.check_suite_id, w.run_attempt, 10,
        coalesce(greatest(s.last_delivery_at, s.ok_read_at), s.first_stored_at),
        w.read_at, w.read_status, w.gone, coalesce(s.app_id, 0) in (0, 15368), 1
    from ci_workflow_runs w
    join ci_check_suites s on s.check_suite_id = w.check_suite_id and not s.stub
    where not w.stub and w.status <> 'completed' and s.status = 'completed'
        and s.completed_attempt = w.run_attempt
        and w.run_attempt = ci_suite_newest_attempt(s.check_suite_id)
        and (w.run_started_at is null or s.updated_at >= w.run_started_at)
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
