-- Refuse rollback while states still depend on graph-only checks.
alter table check_states alter column check_artifact_id set not null;
