-- 20261230053321_ci_lane_evidence.up.sql
--
-- The CI lane's gap rows become observations: a writer inserts one row per observation and changes
-- no evidence column of a stored row afterwards, and every decision is a read over the rows. Each
-- row keeps the reason it was recorded for (reason; null for rows from older writers) and
-- whether the copy durable proved its copies lost (durable_proved; no writer of this release sets
-- it). The functions below are those reads: the copies a row names (ci_gap_copies), the copies of
-- possible loss and of proved loss of an epoch (ci_lane_lost, ci_lane_proved, ci_lane_unproved), the
-- union of covered work ranges of an epoch (ci_lane_covered), whether an unmeasured row is released
-- (ci_gap_released), the lane hold (ci_lane_gap_to, same name and signature as before), whether a
-- work range is proved (ci_loss_proved) and the newest sound lower bound of a work range
-- (ci_loss_bound).
--
-- The copy position records the stream epoch in which an apply last wrote its publish time and the
-- time it wrote (last_applied_published_epoch, last_applied_published_bound). The stored publish
-- time is a bound only while both still match the position: a bind, a stream re-creation and every
-- row stored before this release leave them null, and a writer of an older release that changes
-- the stored time leaves them unequal.
--
-- Every writer of the copy lane (the CI intake, ci-purge and the receipt repair) records in
-- ci_lane_writers, under the lane lock, the writer generation of its code when it takes the lane,
-- before it reads a copy. A writer refuses to write while a writer of a newer generation holds the
-- lane on a live hold (hold_name, holder); otherwise it records its own generation, so a newer
-- writer that finds an older generation knows an older release held the lane since its own write.
--
-- Lock positions before gaps for the intake watch and gaps before work for purge capture.
create table ci_lane_writers (
    lane text primary key,
    generation bigint not null,
    writer text not null,
    holder uuid,
    hold_name text,
    taken_at timestamptz not null
);

alter table ci_event_positions add column last_applied_published_epoch bigint;
alter table ci_event_positions add column last_applied_published_bound timestamptz;

alter table ci_event_gaps add column reason text;
alter table ci_event_gaps add column durable_proved boolean not null default false;

alter table ci_loss_recovery add column request_retained_through bigint;
alter table ci_loss_recovery add column request_earliest_at timestamptz;
alter table ci_loss_recovery add column request_receipt_covered_at timestamptz;
alter table ci_loss_recovery add column request_receipt_covered_epoch bigint not null default 0;
alter table ci_loss_recovery add column request_phase text not null default 'waiting'
    check (request_phase in ('waiting', 'ready', 'unknown', 'finished'));

-- Before this migration, only checkpoint prefixes and passed operator purges wrote loss work.
-- The checkpoint could write work even when its gap merged into another gap or was suppressed.
update ci_loss_recovery set
    request_retained_through = retained_through,
    request_earliest_at = earliest_at,
    request_receipt_covered_at = case when receipt_covered_epoch > 0 and receipt_covered_at >= earliest_at then receipt_covered_at end,
    request_receipt_covered_epoch = case when receipt_covered_epoch > 0 and receipt_covered_at >= earliest_at then receipt_covered_epoch else 0 end,
    request_phase = case when phase = 'ready'
        and (receipt_covered_epoch <= 0 or receipt_covered_at is null or receipt_covered_at < earliest_at)
        then 'waiting' else phase end;

-- The copies a row counts: its extent if it is measured, else none. greatest() keeps the range's
-- bounds in order, so constant folding of this branch with literal arguments cannot raise.
create function ci_gap_copies(p_unmeasured boolean, p_first bigint, p_last bigint)
returns int8multirange language sql immutable as $$
    select case when p_unmeasured or p_first > p_last then '{}'::int8multirange
        else int8multirange(int8range(p_first, greatest(p_first, p_last), '[]')) end
$$;

create function ci_copy_count(p_copies int8multirange) returns bigint language sql immutable as $$
    select coalesce(sum(upper(r) - lower(r)), 0)::bigint from unnest(p_copies) as r
$$;

-- Copies of possible loss of an epoch: every copy a measured row names, proved or not.
create function ci_lane_lost(p_epoch bigint) returns int8multirange language sql stable as $$
    select coalesce(range_agg(int8range(g.first_seq, g.last_seq, '[]')), '{}') from ci_event_gaps g
    where g.stream_epoch = p_epoch and not g.unmeasured and g.first_seq <= g.last_seq
$$;

-- Copies of proved loss of an epoch: the copies measured rows of that epoch prove lost.
create function ci_lane_proved(p_epoch bigint) returns int8multirange language sql stable as $$
    select coalesce(range_agg(int8range(g.first_seq, g.last_seq, '[]')), '{}') from ci_event_gaps g
    where g.stream_epoch = p_epoch and g.durable_proved and not g.unmeasured and g.first_seq <= g.last_seq
$$;

create function ci_lane_unproved(p_epoch bigint) returns int8multirange language sql stable as $$
    select ci_lane_lost(p_epoch) - ci_lane_proved(p_epoch)
$$;

-- The union of the covered work ranges of one epoch.
create function ci_lane_covered(p_epoch bigint) returns int8multirange language sql stable as $$
    select coalesce(range_agg(int8range(l.first_seq, l.last_seq, '[]')), '{}')
    from ci_loss_recovery l where l.stream_epoch = p_epoch and ci_loss_range_covered(l)
$$;

-- Whether an unmeasured row no longer holds the lane. An age alarm with an anchor is released only
-- when the covered work and the proofs of its own epoch both hold the anchor. A guarded replacement
-- is released when the covered work of its epoch holds its span, and at once when its span is empty;
-- the empty span is its own branch, ahead of any branch that builds a range. Every other unmeasured
-- row is opaque and holds the lane.
create function ci_gap_released(p_first bigint, p_last bigint, p_anchor bigint, p_reason text,
    p_covered int8multirange, p_proved int8multirange) returns boolean language sql immutable as $$
    select case
        when p_anchor is not null then p_anchor <@ p_covered and p_anchor <@ p_proved
        when p_reason = 'consumer_recreated' and p_first > p_last then true
        when p_reason = 'consumer_recreated'
            then int8multirange(int8range(p_first, greatest(p_first, p_last), '[]')) <@ p_covered
        else false end
$$;

-- Each legacy gap holds unless it is measured and one covered work range of its epoch contains it.
-- A new measured observation holds where it has the earliest gap_to for an uncovered copy.
-- An unresolved delivery holds its copies until receipt coverage and durable proof both contain them.
-- A new unmeasured observation holds until released.
create or replace function ci_lane_gap_to() returns timestamptz language sql stable as $$
    with e as (
        select d.stream_epoch, ci_lane_covered(d.stream_epoch) as covered, ci_lane_proved(d.stream_epoch) as proved
        from (select distinct stream_epoch from ci_event_gaps) as d
    ), known as (
        select g.stream_epoch, g.gap_to, g.reason, int8multirange(int8range(g.first_seq, g.last_seq, '[]')) as copies,
            coalesce(range_agg(int8range(g.first_seq, g.last_seq, '[]')) over earlier, '{}') as tighter,
            coalesce(range_agg(int8range(g.first_seq, g.last_seq, '[]'))
                filter (where g.reason = 'delivery_gap_absence_unconfirmed') over earlier, '{}') as tighter_unconfirmed
        from ci_event_gaps g where not g.unmeasured and g.first_seq <= g.last_seq
        window earlier as (partition by g.stream_epoch order by g.gap_to, g.id rows between unbounded preceding and 1 preceding)
    )
    select max(t) from (
        select k.gap_to as t from known k join e using (stream_epoch)
        where k.reason is not null and not isempty(case
            when k.reason = 'delivery_gap_absence_unconfirmed' then
                k.copies - (e.covered * e.proved) - k.tighter_unconfirmed - (k.tighter - e.covered)
            else k.copies - e.covered - k.tighter
        end)
        union all
        select g.gap_to from ci_event_gaps g join e using (stream_epoch)
        where g.reason is not null and g.unmeasured
            and not ci_gap_released(g.first_seq, g.last_seq, g.unapplied_from, g.reason, e.covered, e.proved)
        union all
        select g.gap_to from ci_event_gaps g
        where g.reason is null and (g.unmeasured or not exists (
            select from ci_loss_recovery l
            where l.stream_epoch = g.stream_epoch and l.first_seq <= g.first_seq and l.last_seq >= g.last_seq
                and ci_loss_range_covered(l)))
    ) as holds
$$;

-- Whether every copy of a work range is in the union of the proofs of its epoch.
create function ci_loss_proved(p_epoch bigint, p_first bigint, p_last bigint) returns boolean language sql stable as $$
    select int8multirange(int8range(p_first, greatest(p_first, p_last), '[]')) <@ ci_lane_proved(p_epoch)
$$;

-- The newest sound lower bound of a work range: its own bound, or a later gap_from of a measured or
-- guarded row of the same extent. A row stored before this release counts only when an operator
-- purge wrote it from a stored copy: the intake of that release could store a synthetic publish time.
create function ci_loss_bound(p_epoch bigint, p_first bigint, p_last bigint, p_earliest timestamptz)
returns timestamptz language sql stable as $$
    select greatest(p_earliest, (select max(g.gap_from) from ci_event_gaps g
        where g.stream_epoch = p_epoch and g.first_seq = p_first and g.last_seq = p_last
            and (not g.unmeasured or g.reason = 'consumer_recreated')
            and (g.reason is not null or g.operator_purge)))
$$;

-- The read role dispatch_reader reads the new columns and table, as it reads the rest of the CI
-- lane; none holds a credential, a key or a token. The functions run with the caller's privileges
-- and take scalar arguments, so a reader needs only these column grants to call them.
do $$
begin
    if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        return;
    end if;
    grant select (lane, generation, writer, holder, hold_name, taken_at) on public.ci_lane_writers to dispatch_reader;
    grant select (last_applied_published_epoch, last_applied_published_bound) on public.ci_event_positions to dispatch_reader;
    grant select (durable_proved, reason) on public.ci_event_gaps to dispatch_reader;
    grant select (request_retained_through, request_earliest_at, request_receipt_covered_at,
        request_receipt_covered_epoch, request_phase) on public.ci_loss_recovery to dispatch_reader;
end
$$;
