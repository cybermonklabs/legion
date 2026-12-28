-- pgmigrate:non-transactional
-- A changed document must find each check-state set that names it without scanning unrelated sets.
create index concurrently if not exists check_state_sets_artifact
    on public.check_state_sets (check_artifact_id);
