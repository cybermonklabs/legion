-- Keep one alarm per interval without a recent CI coverage checkpoint, even across failover.
alter table ci_event_positions add column receipt_coverage_alarmed boolean not null default false;
