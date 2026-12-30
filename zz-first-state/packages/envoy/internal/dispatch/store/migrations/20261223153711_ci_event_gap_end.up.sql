-- pgmigrate:non-transactional
-- The merge decision needs only the greatest recorded end, even after a gap closes.
create index concurrently if not exists ci_event_gap_end on ci_event_gaps (gap_to);
