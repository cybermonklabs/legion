-- The highest CI lane generation when this release migrated. A listener of an earlier release
-- could store a copy with no receipt, so only an activation above it proves receipt coverage.
create table ci_lane_receipt_first (generation bigint primary key);
insert into ci_lane_receipt_first select coalesce(max(generation), 0) from ci_lane_controls;

-- A gap the intake recorded for a consumer or a stream re-created under it: its extent is unknown.
alter table ci_event_gaps add column unmeasured boolean not null default false;

-- A loss range of the copy stream is covered once its receipt coverage was proved at or after the
-- range was observed. The listener stores each delivery's receipt before its copy, so a covered
-- range holds a receipt for every copy it lost.
create function ci_loss_range_covered(l ci_loss_recovery) returns boolean language sql immutable as $$
    select coalesce(l.phase in ('ready', 'finished') and l.receipt_covered_epoch <> 0 and l.receipt_covered_at >= l.observed_at, false)
$$;

-- The end of the latest lane gap that no covered loss range holds whole.
create function ci_lane_gap_to() returns timestamptz language sql stable as $$
    select max(g.gap_to) from ci_event_gaps g
    where not exists (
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
