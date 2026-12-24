-- One cursor per proven prefix, not per delivered event. Keep it open for late
-- receipts even when one scan has reached its end.
create table ci_loss_recovery (
    id bigint generated always as identity primary key,
    stream_epoch bigint not null,
    first_seq bigint not null,
    last_seq bigint not null,
    retained_through bigint not null,
    earliest_at timestamptz not null,
    observed_at timestamptz not null,
    checked_at timestamptz not null default '-infinity',
    phase text not null check (phase in ('waiting', 'ready', 'finished', 'unknown')),
    after_raw bigint not null default 0,
    after_receipt bigint not null default 0,
    after_guid text not null default '',
    unknown_reason text not null default '',
    check (first_seq > 0 and last_seq >= first_seq and retained_through >= last_seq),
    unique (stream_epoch, first_seq, last_seq)
);
create index ci_loss_recovery_open on ci_loss_recovery (checked_at, id) where phase in ('waiting', 'ready');

-- Pin the end of an interior scan so a busy stream cannot keep it from wrapping
-- back to retained copies or receipts that committed after their position passed.
create table ci_loss_interior_scan (
    stream_epoch bigint primary key,
    through_seq bigint not null,
    after_raw bigint not null,
    after_receipt bigint not null,
    after_guid text not null
);
