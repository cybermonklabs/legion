-- Keep source anchors and retry clocks private to the receipt producer. V2 rows use
-- send_after rather than settled, so a V1 sender never handles a V2 receipt.
alter table dispatch_write_population_receipts
    add column source_anchor jsonb,
    add column send_after timestamptz;

-- The index starts empty: V1 does not write send_after.
-- squawk-ignore require-concurrent-index-creation
create index dispatch_write_population_v2_pending
    on dispatch_write_population_receipts (send_after, event_id) where send_after is not null;

create table dispatch_write_population_attempts (
    covered_to timestamptz not null,
    project_key text not null,
    retry_at timestamptz not null,
    primary key (covered_to, project_key)
);
