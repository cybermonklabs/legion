-- 20270101091000_ci_lane_gap_cover.up.sql
--
-- The listener now stores each CI receipt before its copy, so a loss range whose receipt coverage
-- is proved holds a receipt for every copy it lost, and the lane gap it holds stops marking statuses
-- status_before_lane_gap (ci_lane_gap_to, read by the record and the window evidence stamp). A range
-- covers only under a lane activation published after this migration ran (the applied_at of its
-- schema_migrations row, ci_lane_controls.published_at) and while no copy-first receipt was stored
-- under it (copy_first_at of the receipts reader's ci_event_positions row). Gap rows are of unknown
-- extent unless the intake or the purge records it (unmeasured); a gap the intake records for a copy
-- left unworked past the stream's age limit names
-- the first copy the copy durable had not acknowledged (unapplied_from), and a lost prefix measured
-- later that holds that copy measures the row at it. The intake keeps a ledger of the receipts it
-- commits (ci_receipt_commits, ledger_from, ack_unproved_at, receipt_ledger_covered_at), and a receipt row keeps the creation
-- time of the status it names (status_created_at). A status receipt row's answer moves only in a
-- transaction that says it follows the status-version rule, and a claim written in any other
-- transaction is marked as not this release's (claim_versioned false), so a Dispatch rolled back past
-- this release can neither settle the row under the older rule nor keep it claimed from this
-- release's loss scan (ci_receipt_version_rule). Tables are locked in the order live writers take
-- them: what the CI intake writes before its position, then ci_event_positions, then ci_event_gaps.
set local lock_timeout = '1s';

alter table ci_lane_controls add column published_at timestamptz;

alter table ci_receipt_debts add column status_created_at timestamptz;
alter table ci_receipt_debts add column status_id bigint;
alter table ci_receipt_debts add column read_attempts bigint not null default 0;
alter table ci_receipt_debts add column claim_versioned boolean not null default false;

create table ci_receipt_commits (stream_epoch bigint not null, seq bigint not null, primary key (stream_epoch, seq));
alter table ci_event_positions add column ack_unproved_at timestamptz;
alter table ci_event_positions add column ledger_from bigint;
alter table ci_event_positions add column copy_first_at timestamptz;

-- A range's receipt coverage decides its reads as before (receipt_covered_at); only a coverage that
-- the receipt intake's ledger also proves clears the lane gaps the range holds.
alter table ci_loss_recovery add column receipt_ledger_covered_at timestamptz;

alter table ci_event_gaps add column unmeasured boolean not null default true;
update ci_event_gaps set unmeasured = false where operator_purge;
alter table ci_event_gaps add column unapplied_from bigint;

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
revoke execute on function ci_receipt_version_rule() from public;

create trigger ci_receipt_version_rule before update of answered_through, claimed_through on ci_receipt_debts
    for each row execute function ci_receipt_version_rule();

create function ci_loss_range_covered(l ci_loss_recovery) returns boolean language sql stable as $$
    select coalesce(l.phase in ('ready', 'finished') and l.receipt_covered_epoch <> 0 and l.receipt_ledger_covered_at >= l.observed_at
        and exists (
            select from ci_lane_controls c, public.schema_migrations m
            where c.generation = (select max(generation) from ci_lane_controls) and c.op = 'activate'
                and m.version = 20270101091000 and c.published_at > m.applied_at + interval '5 minutes'
                and case when l.first_seq <= 1 then least(l.earliest_at, to_timestamp(l.stream_epoch / 1000000.0)) else l.earliest_at end
                    > c.recorded_at + interval '5 minutes'
                and not exists (select from ci_event_positions s where s.durable = 'dispatch-ci-receipts' and s.worker = 0
                    and s.copy_first_at >= c.recorded_at - interval '5 minutes')), false)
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

-- A view is current only where each status that it shows as passed, failed or running was proved
-- after the live gap end: the newest end of a recorded gap that is unmeasured or that no covered
-- loss range holds (ci_lane_gap_to, through the stamp). A status that the view holds is in none of
-- the three sets, and it does not refuse the view: the head's checks would stay unread until the
-- status is proved (20261230050800).
--
-- A view stamped with a gap end later than the live one is not current either. The live end moves
-- back only where a loss range becomes covered and the gaps it holds stop counting; max(gap_to),
-- which the release before reads, never moves back. Such a view holds each status not proved after
-- its stamped end, also one that the live end no longer holds, so the window reads the head again
-- rather than keep that status's checks unread.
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
        and not coalesce((p_view #>> '{evidence,gap_to}')::timestamptz > coalesce(e.gap_to, '-infinity'), false)
        and not exists (
            select from ci_commit_statuses s where lower(s.repo) = lower(p_repo) and s.head_sha = p_head
                and ((p_view -> 'passed') ? s.context or (p_view -> 'failed') ? s.context or (p_view -> 'running') ? s.context)
                and e.gap_to is not null
                and coalesce(ci_status_proved_at(s.newer_at, s.status_read_at, exists (
                    select from pull_request_heads h
                    where lower(h.repo) = lower(p_repo) and h.head_sha = p_head and h.state = 'open')) < e.gap_to, true))
        and not exists (select from ci_receipt_uncovered d where d.repo = lower(p_repo) and d.head_sha = p_head),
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
    grant select (published_at) on public.ci_lane_controls to dispatch_reader;
    grant select (claim_versioned, read_attempts, status_created_at, status_id) on public.ci_receipt_debts to dispatch_reader;
    grant select (seq, stream_epoch) on public.ci_receipt_commits to dispatch_reader;
    grant select (ack_unproved_at, copy_first_at, ledger_from) on public.ci_event_positions to dispatch_reader;
    grant select (unapplied_from, unmeasured) on public.ci_event_gaps to dispatch_reader;
    grant select (receipt_ledger_covered_at) on public.ci_loss_recovery to dispatch_reader;
end
$$;
