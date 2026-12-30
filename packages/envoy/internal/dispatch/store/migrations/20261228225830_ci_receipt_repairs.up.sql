-- 20261228225830_ci_receipt_repairs.up.sql
--
-- The CI receipt repair keeps its proof, its terminal outcomes and its claims on rows of their own,
-- keyed by what a GitHub read targets, rather than on the receipt rows.
--
-- ci_receipt_proofs holds, for each evidence key (stream, epoch, repository, head, kind, object,
-- context, attempt), the verified answers that cover it: a pair (covered_through, the newest status
-- version the answer showed). A receipt is covered by a pair when its copy sequence is at or below
-- covered_through and its status version, if it names one, is at or below the pair's. The table
-- keeps only pairs no other pair dominates, so two answers that each prove what the other does not
-- both stay. A status answer without a GitHub id (GraphQL) stores status id -1, so it covers no
-- receipt of its own second; an answer of another kind stores ('-infinity', 0).
--
-- ci_receipt_ends records, per evidence key and receipt status version, the boundary through which
-- no read is made again: a terminal answer (404, 410, 422, a body too large) or three reads that
-- did not show the version. An ended receipt stays uncovered evidence; it is only no longer owed.
--
-- ci_receipt_repairs holds the claim of one read: its key is the object a read names (the head only
-- for a commit status), its generation comes from ci_receipt_claim_gen, and the claim ends at
-- claim_until with no writer. Every claim effect names its generation. Once the broker stored a
-- read's covering answer, the claim's lease extends to a day (answer_stored_at). attempted_through
-- remains after the lease ends, so an ambiguous sent request does not authorize another read of
-- the same receipt. A release of a request that never went out restores the preceding boundary.
--
-- ci_receipt_debts.covered_seq is a per-row mark, written only as raw_seq, by the prune for a
-- receipt whose own delivery applied and by the loss scan for a row a proof or a fact covers, and
-- set back to 0 by a trigger when the row's status version changes.
--
-- server_process_ci_receipt_repair records each server process that repairs receipts by these
-- rows (processes.CIReceiptRepair), as server_process_rank_lock_order (20261217112819) records its
-- fact, so this migration takes no lock on server_processes. ci_receipt_repair_drained() is true
-- while no server_processes row with a heartbeat in the last 10 minutes (store.OwnerLockLegacyWindow)
-- lacks that registration. Until then ci_receipt_covered reads the release before's rule
-- (answered_through and the facts), whose marks this release cannot prove, and the repair pass of
-- this release does nothing; once drained it reads covered_seq, the proofs and the facts, and no
-- longer trusts answered_through. A rollback needs no step: a process of the release before
-- registers nothing, and the function returns to the earlier rule while it lives.
create table server_process_ci_receipt_repair (
    instance uuid primary key,
    ci_receipt_repair bigint not null
);

alter table ci_receipt_debts add column covered_seq bigint not null default 0;

-- A receipt row whose status version changes is open again: a mark proves the row's version, so
-- covered_seq goes back to 0 in every build's update, the release before's among them, which knows
-- nothing of the column.
create function ci_receipt_version_reopens() returns trigger language plpgsql as $$
begin
    if (new.status_created_at, new.status_id) is distinct from (old.status_created_at, old.status_id) then
        new.covered_seq := 0;
    end if;
    return new;
end
$$;

create trigger ci_receipt_version_reopens before update of status_created_at, status_id on ci_receipt_debts
    for each row execute function ci_receipt_version_reopens();

create sequence ci_receipt_claim_gen as bigint;

create table ci_receipt_repairs (
    raw_stream text not null,
    stream_epoch bigint not null,
    repo text not null,
    kind text not null,
    object_id bigint not null,
    context text not null,
    attempt bigint not null,
    head_key text not null,
    claim_gen bigint not null default 0,
    claim_through bigint not null default 0,
    attempted_through bigint not null default 0,
    claim_until timestamptz,
    answer_stored_at timestamptz,
    updated_at timestamptz not null default clock_timestamp(),
    primary key (raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key),
    check ((claim_through = 0) = (claim_until is null)),
    check (claim_through >= 0 and attempted_through >= 0),
    check (claim_through = 0 or claim_gen > 0),
    check (answer_stored_at is null or claim_through > 0)
);

create table ci_receipt_proofs (
    raw_stream text not null,
    stream_epoch bigint not null,
    repo text not null,
    head_sha text not null,
    kind text not null,
    object_id bigint not null,
    context text not null,
    attempt bigint not null,
    covered_through bigint not null check (covered_through > 0),
    covered_status_at timestamptz not null,
    covered_status_id bigint not null,
    updated_at timestamptz not null default clock_timestamp(),
    primary key (raw_stream, stream_epoch, repo, head_sha, kind, object_id, context, attempt, covered_through, covered_status_at, covered_status_id)
);

create table ci_receipt_ends (
    raw_stream text not null,
    stream_epoch bigint not null,
    repo text not null,
    head_sha text not null,
    kind text not null,
    object_id bigint not null,
    context text not null,
    attempt bigint not null,
    status_at timestamptz not null,
    status_id bigint not null,
    ended_through bigint not null default 0,
    ended_reason text not null default '',
    unproved_reads bigint not null default 0,
    unproved_gen bigint not null default 0,
    updated_at timestamptz not null default clock_timestamp(),
    primary key (raw_stream, stream_epoch, repo, head_sha, kind, object_id, context, attempt, status_at, status_id),
    check (ended_reason in ('', 'not_found', 'gone', 'unprocessable', 'too_large', 'unproved')),
    check ((ended_through = 0) = (ended_reason = '')),
    check (ended_through >= 0 and unproved_reads >= 0)
);

create function ci_receipt_repair_drained() returns boolean language sql stable as $$
    select not exists (
        select from public.server_processes p
        where p.heartbeat_at > now() - interval '10 minutes'
            and coalesce((select r.ci_receipt_repair from public.server_process_ci_receipt_repair r
                where r.instance = p.instance), 0) < 1)
$$;

-- An earlier writer recorded its claim before contacting GitHub. The claim establishes an
-- attempted read, even though the earlier writer's answer mark cannot prove coverage.
-- A writer that did not check the status version cannot hold a receipt that now names one.
create function ci_receipt_legacy_attempted(d public.ci_receipt_debts) returns boolean language sql stable as $$
    select exists (
        select from public.ci_receipt_debts p
        where (p.stream_epoch, p.repo, p.kind, p.object_id, p.context, p.attempt, p.raw_stream) =
            (d.stream_epoch, d.repo, d.kind, d.object_id, d.context, d.attempt, d.raw_stream)
            and (p.kind <> 'status' or p.head_sha = d.head_sha)
            and (p.status_created_at, coalesce(p.status_id, 0)) is not distinct from
                (d.status_created_at, coalesce(d.status_id, 0))
            and (d.status_created_at is null or p.claim_versioned)
            and p.claimed_through > 0 and p.claimed_through >= d.raw_seq)
$$;

create function ci_receipt_covered(d public.ci_receipt_debts) returns boolean language sql stable as $$
    select case when public.ci_receipt_repair_drained() then
            d.raw_seq <= d.covered_seq
            or exists (
                select from public.ci_receipt_proofs p
                where (p.raw_stream, p.stream_epoch, p.repo, p.head_sha, p.kind, p.object_id, p.context, p.attempt) =
                    (d.raw_stream, d.stream_epoch, d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt)
                    and p.covered_through >= d.raw_seq
                    and (d.status_created_at is null
                        or (d.status_created_at, coalesce(d.status_id, 0)) <= (p.covered_status_at, p.covered_status_id)))
        else d.raw_seq <= d.answered_through end
        or exists (
            select from public.applied_deliveries a
            where a.delivery_id = d.delivery_guid and a.effect = 'ci_' || d.kind
                and not exists (select from public.ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect))
        or exists (
            select from public.ci_lane_covers c join public.ci_lane_controls l using (generation)
            where d.raw_stream = 'ENVOY_NOTIFICATIONS'
                and c.repo = d.repo and c.head_sha = d.head_sha and l.op = 'activate'
                and (l.stream_epoch, l.stream_seq) >= (d.stream_epoch, d.raw_seq))
$$;

create function ci_receipt_ended(d public.ci_receipt_debts) returns boolean language sql stable as $$
    select exists (
        select from public.ci_receipt_ends e
        where (e.raw_stream, e.stream_epoch, e.repo, e.head_sha, e.kind, e.object_id, e.context, e.attempt) =
            (d.raw_stream, d.stream_epoch, d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt)
            and (e.status_at, e.status_id) = (coalesce(d.status_created_at, '-infinity'), coalesce(d.status_id, 0))
            and e.ended_through >= d.raw_seq)
$$;

-- A receipt is owed while nothing covers it, no terminal outcome ended its version, and its delivery
-- is not parked for a replay (no_handler, lock_conflict), which is an accepted temporary disposition:
-- the replay applies it, or parks it as poison, and then it is owed again.
create function ci_receipt_owes(d public.ci_receipt_debts) returns boolean language sql stable as $$
    select not public.ci_receipt_covered(d) and not public.ci_receipt_ended(d)
        and not exists (
            select from public.ci_event_parked p
            where p.delivery = d.delivery_guid and p.kind = d.kind and p.reason in ('no_handler', 'lock_conflict'))
$$;

create view ci_receipt_owed as
select d.repo, d.repository_id, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.delivery_guid,
    d.stream_epoch, d.raw_seq, d.received_at, d.receipt_seq, d.raw_stream, d.status_created_at, d.status_id
from public.ci_receipt_debts d
where public.ci_receipt_owes(d);

-- A loss range is finished, a read only and no stored phase, once its receipt-coverage window is
-- complete and no receipt of it from p_from on is owed. A dedicated range needs its recorded window;
-- a legacy range (the notification stream) records none and counts its time since the loss.
create function ci_loss_range_finished(l public.ci_loss_recovery, p_stream text, p_from bigint, p_ttl interval)
returns boolean language sql stable as $$
    select coalesce(l.phase in ('ready', 'finished')
        and case
            when l.receipt_covered_epoch <> 0 then l.receipt_covered_at >= l.observed_at + p_ttl
            when p_stream = 'ENVOY_NOTIFICATIONS' then now() >= l.observed_at + p_ttl
            else false end
        and not exists (
            select from public.ci_receipt_debts d
            where d.raw_stream = p_stream and d.stream_epoch = l.stream_epoch
                and d.raw_seq between p_from and l.last_seq and d.raw_seq > d.covered_seq
                and public.ci_receipt_owes(d)), false)
$$;

-- The view keeps its 16 columns in their order, so its grant and its readers stay as they were.
create or replace view ci_receipt_uncovered as
select d.repo, d.repository_id, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.delivery_guid, d.stream_epoch,
    d.raw_seq, d.received_at, d.claimed_through, d.answered_through, d.receipt_seq, d.recovery_checked, d.raw_stream
from public.ci_receipt_debts d
where not public.ci_receipt_covered(d);

-- The read role dispatch_reader reads the new tables, column and view, as it reads the rest of the CI
-- lane (20261224052013); none holds a credential, a key or a token. ci_receipt_covered runs as the
-- caller, and the role already reads every table it names.
do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (instance, ci_receipt_repair) on public.server_process_ci_receipt_repair to dispatch_reader;
        grant select (covered_seq) on public.ci_receipt_debts to dispatch_reader;
        grant select (raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key, claim_gen,
            claim_through, attempted_through, claim_until, answer_stored_at, updated_at) on public.ci_receipt_repairs to dispatch_reader;
        grant select (raw_stream, stream_epoch, repo, head_sha, kind, object_id, context, attempt, covered_through,
            covered_status_at, covered_status_id, updated_at) on public.ci_receipt_proofs to dispatch_reader;
        grant select (raw_stream, stream_epoch, repo, head_sha, kind, object_id, context, attempt, status_at, status_id,
            ended_through, ended_reason, unproved_reads, unproved_gen, updated_at) on public.ci_receipt_ends to dispatch_reader;
        grant select (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch,
            raw_seq, received_at, receipt_seq, raw_stream, status_created_at, status_id) on public.ci_receipt_owed to dispatch_reader;
    end if;
end
$$;
