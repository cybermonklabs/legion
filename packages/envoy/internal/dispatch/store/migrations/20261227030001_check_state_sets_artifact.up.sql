-- A changed document must find each check-state set that names it without scanning unrelated sets.
set local lock_timeout = '500ms';
create index check_state_sets_artifact
    on public.check_state_sets (check_artifact_id);
