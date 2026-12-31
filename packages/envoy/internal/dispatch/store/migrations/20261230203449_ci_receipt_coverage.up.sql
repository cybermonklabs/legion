-- The receipt intake records the start of the fetch that proved a committed prefix.
alter table ci_event_positions
    add column covered_through_seq bigint not null default 0,
    add column covered_at timestamptz,
    add column last_receipt_fetch_at timestamptz;

grant select (covered_through_seq, covered_at, last_receipt_fetch_at) on ci_event_positions to dispatch_reader;
