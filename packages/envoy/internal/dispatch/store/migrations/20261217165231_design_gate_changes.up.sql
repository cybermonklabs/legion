-- Each change of an issue's design-gate record: the gates its rows hold and the open reading of
-- its publication, which the merge bot reads (mergebotstore.DesignGate). writeDesignGates
-- (api/issue_design_gates.go) appends one row in the write's own transaction where the record it
-- leaves differs from the one it found, so a republish of the same record appends none. The
-- merge window's decision journal takes a row's id as its design_gate event's source_id, and
-- GET /api/v2/design-gate-changes serves the rows of a day.
-- Rollout: a new table that no released build reads or writes.
create table design_gate_changes (
    id bigint generated always as identity primary key,
    issue text not null references issues (key) on delete cascade,
    changed_at timestamptz not null default clock_timestamp()
);

create index design_gate_changes_issue on design_gate_changes (issue, id);
create index design_gate_changes_changed_at on design_gate_changes (changed_at, id);
