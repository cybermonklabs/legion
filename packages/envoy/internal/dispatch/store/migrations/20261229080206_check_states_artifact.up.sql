-- pgmigrate:non-transactional
-- A changed document must find each check state that names it without scanning unrelated states.
create index concurrently if not exists check_states_artifact
    on public.check_states (check_artifact_id);
