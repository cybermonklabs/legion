-- Rollback of 20261223120055_merge_window_events.up.sql, run by hand in one transaction
-- (internal/dispatch/store/README.md, "Migration guardrails").
alter table pull_request_window_files
    drop column deletions,
    drop column additions,
    drop column changed_files;

alter table pull_request_window_facts
    drop column deletions,
    drop column additions,
    drop column changed_files;

alter table merge_window_repositories
    drop column code_owners_owed,
    drop column repair_passes,
    drop column mergeable_unknown_base,
    drop column mergeable_unknown_reads,
    drop column base_moved_at,
    drop column complete_read_at;

drop table merge_window_base_moves_owed;
drop table merge_window_event_stream;
drop table merge_window_event_gaps;
drop table merge_window_repairs;
drop table merge_window_event_positions;

delete from schema_migrations where version = 20261223120055;
