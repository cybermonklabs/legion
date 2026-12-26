-- The Overview's last failed attempt (dispatch-activity-overview), kept apart from its pass.
-- A pass that fails before any pass ever finished has no row to mark: activity_overview_pass
-- holds what a pass read, and a failed attempt read nothing. Marking it on the pass row would
-- either update nothing, which loses the failure, or invent a pass that never happened. So the
-- attempt is its own row, and a read with no pass answers missing with this reason rather than
-- missing with no reason at all.
create table activity_overview_attempt (
    one boolean primary key default true check (one),
    failed_at timestamptz not null,
    reason text not null
);
