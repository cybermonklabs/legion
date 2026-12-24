-- Keep the copier-only body and scope outside the global event log served by older builds.
create table dispatch_write_population_receipts (
    event_id bigint primary key references events(id) on delete cascade,
    project_key text not null,
    covered_to timestamptz not null,
    body jsonb not null,
    settled boolean not null default false,
    unique (covered_to, project_key)
);

create index dispatch_write_population_pending on dispatch_write_population_receipts (event_id) where not settled;
