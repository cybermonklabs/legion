-- 20261228151437_ci_lane_gap_cover.up.sql
--
-- The listener now stores each CI receipt before its copy, so a loss range whose receipt coverage
-- is proved holds a receipt for every copy it lost, and the lane gap it holds stops marking statuses
-- status_before_lane_gap (ci_lane_gap_to, read by the record and the window evidence stamp). A range
-- covers only under a lane activation made after this migration (ci_lane_receipt_first,
-- ci_lane_controls.published_at) and while no copy-first receipt was stored under it
-- (ci_lane_copy_first). Gap rows are of unknown extent unless the intake or the purge records it
-- (unmeasured); a gap the intake records for a copy left unworked past the stream's age limit names
-- the first copy the copy durable had not acknowledged (unapplied_from), and a lost prefix measured
-- later that holds that copy measures the row at it. The intake keeps a ledger of the receipts it
-- commits (ci_receipt_commits, ledger_from, ack_unproved_at), a status records when GitHub's state of
-- it was last known (known_at), and a receipt row keeps the creation time of the status it names
-- (status_created_at). The window validator refuses a view without this release's lane_gap_rule
-- mark while the head holds a status known before the live gap end, since an earlier release reads
-- freshness from the last message. A status receipt row's answer moves only in a transaction that
-- says it follows the status-version rule, and a claim written in any other transaction is marked as
-- not this release's (claim_versioned false), so a Dispatch rolled back past this release can
-- neither settle the row under the older rule nor keep it claimed from this release's loss scan
-- (ci_receipt_version_rule). Tables are locked in the order live writers take them: what the CI
-- intake writes before its position, then ci_event_positions, then ci_event_gaps.
create table ci_lane_receipt_first (generation bigint primary key, migrated_at timestamptz not null default clock_timestamp());
insert into ci_lane_receipt_first (generation) select coalesce(max(generation), 0) from ci_lane_controls;

alter table ci_lane_controls add column published_at timestamptz;

alter table ci_commit_statuses add column known_at timestamptz;
alter table ci_commit_statuses add column known_status_created_at timestamptz;
alter table ci_commit_statuses add column known_status_id bigint;
alter table ci_receipt_debts add column status_created_at timestamptz;
alter table ci_receipt_debts add column status_id bigint;
alter table ci_receipt_debts add column read_attempts bigint not null default 0;
alter table ci_receipt_debts add column claim_versioned boolean not null default false;

create table ci_receipt_commits (stream_epoch bigint not null, seq bigint not null, primary key (stream_epoch, seq));
alter table ci_event_positions add column ack_unproved_at timestamptz;
alter table ci_event_positions add column ledger_from bigint;

alter table ci_event_gaps add column unmeasured boolean not null default true;
update ci_event_gaps set unmeasured = false where operator_purge;
alter table ci_event_gaps add column unapplied_from bigint;

create table ci_lane_copy_first (one boolean primary key default true check (one), published_at timestamptz not null);

create function ci_receipt_version_rule() returns trigger language plpgsql as $$
begin
    if old.status_created_at is not null
        and current_setting('dispatch.ci_receipt_rule', true) is distinct from 'status_version' then
        if new.answered_through > old.answered_through then
            new.answered_through := old.answered_through;
        end if;
        if new.claimed_through is distinct from old.claimed_through then
            new.claim_versioned := false;
        end if;
    end if;
    return new;
end
$$;

create trigger ci_receipt_version_rule before update of answered_through, claimed_through on ci_receipt_debts
    for each row execute function ci_receipt_version_rule();

-- A read's start is on Dispatch's clock and counts as it is; known_at holds it only where it is after
-- the status's GitHub creation time. A GitHub creation time counts 5 seconds early
-- (mergewindow.GitHubClockSkew), since the lane gap's end is on Dispatch's clock and GitHub's clock
-- can run ahead of it. cievents' statusRow.knownAt computes the same.
create function ci_status_known_at(s ci_commit_statuses) returns timestamptz language sql immutable as $$
    select case
        when s.known_at is not null and s.known_status_created_at is not distinct from s.created_at
            and coalesce(s.known_status_id, 0) = coalesce(s.status_id, 0)
            and (s.created_at is null or s.known_at > s.created_at)
        then s.known_at
        else s.created_at - interval '5 seconds' end
$$;

create function ci_loss_range_covered(l ci_loss_recovery) returns boolean language sql stable as $$
    select coalesce(l.phase in ('ready', 'finished') and l.receipt_covered_epoch <> 0 and l.receipt_covered_at >= l.observed_at
        and exists (
            select from ci_lane_controls c, ci_lane_receipt_first f
            where c.generation = (select max(generation) from ci_lane_controls) and c.op = 'activate'
                and c.generation > f.generation and c.published_at > f.migrated_at + interval '5 minutes'
                and case when l.first_seq <= 1 then least(l.earliest_at, to_timestamp(l.stream_epoch / 1000000.0)) else l.earliest_at end
                    > c.recorded_at + interval '5 minutes'
                and not exists (select from ci_lane_copy_first s where s.published_at >= c.recorded_at - interval '5 minutes')), false)
$$;

create function ci_lane_gap_to() returns timestamptz language sql stable as $$
    select max(g.gap_to) from ci_event_gaps g
    where g.unmeasured or not exists (
        select from ci_loss_recovery l
        where l.stream_epoch = g.stream_epoch and l.first_seq <= g.first_seq and l.last_seq >= g.last_seq
            and ci_loss_range_covered(l))
$$;

create or replace function ci_window_evidence_stamp(p_repo text, p_head text)
returns table (generation bigint, repository_id bigint, lane_generation bigint, gap_to timestamptz)
language sql stable as $$
    select coalesce(named.generation, 0) + coalesce(aliased.generation, 0), coalesce(r.id, 0),
        coalesce((select max(generation) from ci_lane_controls), 0), ci_lane_gap_to()
    from ci_evidence_repository_id(p_repo) as r(id)
    left join ci_head_evidence named on named.repo = lower(p_repo) and named.head_sha = p_head
    left join ci_head_evidence aliased on aliased.repo = 'id:' || r.id and aliased.head_sha = p_head
$$;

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
            select from ci_commit_statuses s where lower(s.repo) = lower(p_repo) and s.head_sha = p_head
                and coalesce(ci_status_known_at(s), '-infinity') >= least(coalesce((p_view #>> '{evidence,gap_to}')::timestamptz, '-infinity'), coalesce(e.gap_to, '-infinity'))
                and coalesce(ci_status_known_at(s), '-infinity') < greatest(coalesce((p_view #>> '{evidence,gap_to}')::timestamptz, '-infinity'), coalesce(e.gap_to, '-infinity')))
        and not exists (select from ci_receipt_uncovered d where d.repo = lower(p_repo) and d.head_sha = p_head)
        and (coalesce(p_view #>> '{evidence,lane_gap_rule}' = 'known_at', false) or e.gap_to is null or not exists (
            select from ci_commit_statuses s where lower(s.repo) = lower(p_repo) and s.head_sha = p_head
                and coalesce(ci_status_known_at(s), '-infinity') < e.gap_to)),
        false)
    from ci_window_evidence_stamp(p_repo, p_head) e
$$;

-- The read role dispatch_reader reads the tables and columns above, as it reads the rest of the CI
-- lane (20261224052013); none holds a credential, a key or a token. A grant takes no lock that a
-- read or a write of the table waits on.
do $$
begin
    if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        return;
    end if;
    grant select (generation, migrated_at) on public.ci_lane_receipt_first to dispatch_reader;
    grant select (published_at) on public.ci_lane_controls to dispatch_reader;
    grant select (known_at, known_status_created_at, known_status_id) on public.ci_commit_statuses to dispatch_reader;
    grant select (claim_versioned, read_attempts, status_created_at, status_id) on public.ci_receipt_debts to dispatch_reader;
    grant select (seq, stream_epoch) on public.ci_receipt_commits to dispatch_reader;
    grant select (ack_unproved_at, ledger_from) on public.ci_event_positions to dispatch_reader;
    grant select (unapplied_from, unmeasured) on public.ci_event_gaps to dispatch_reader;
    grant select (one, published_at) on public.ci_lane_copy_first to dispatch_reader;
end
$$;
