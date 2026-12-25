create table ci_lane_receipt_first (generation bigint primary key, migrated_at timestamptz not null default clock_timestamp());
insert into ci_lane_receipt_first (generation) select coalesce(max(generation), 0) from ci_lane_controls;

alter table ci_lane_controls add column published_at timestamptz;

alter table ci_event_gaps add column unmeasured boolean not null default true;
update ci_event_gaps set unmeasured = false where operator_purge;

alter table ci_receipt_debts add column receipt_epoch bigint not null default 0;
alter table ci_receipt_debts add column raw_exact boolean not null default true;

create table ci_receipt_commits (stream_epoch bigint not null, seq bigint not null, primary key (stream_epoch, seq));
alter table ci_event_positions add column ack_unproved_at timestamptz;
alter table ci_event_positions add column ledger_from bigint;

create table ci_lane_copy_first (one boolean primary key default true check (one), published_at timestamptz not null);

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
                and s.last_message_at >= least(coalesce((p_view #>> '{evidence,gap_to}')::timestamptz, '-infinity'), coalesce(e.gap_to, '-infinity'))
                and s.last_message_at < greatest(coalesce((p_view #>> '{evidence,gap_to}')::timestamptz, '-infinity'), coalesce(e.gap_to, '-infinity')))
        and not exists (select from ci_receipt_uncovered d where d.repo = lower(p_repo) and d.head_sha = p_head),
        false)
    from ci_window_evidence_stamp(p_repo, p_head) e
$$;
