-- The notices of an event that an older build could not bring to a role, and the places of four jobs that have ended. Nothing
-- points to these tables, and they point to nothing.
--
-- No .down.sql: a release at or above the rollback floor runs without the tables.
set local lock_timeout = '500ms';
lock table public.outbox_role_undelivered_notes,
  public.anchor_artifact_spelling_fill,
  public.meaning_vectors_stale_sweep,
  public.workflow_step_fill,
  public.session_projects_filled in access exclusive mode nowait;
-- legion-envoy-v@RELEASE@ stopped using outbox_role_undelivered_notes.
-- squawk-ignore ban-drop-table
drop table public.outbox_role_undelivered_notes;
-- legion-envoy-v@RELEASE@ stopped using anchor_artifact_spelling_fill.
-- squawk-ignore ban-drop-table
drop table public.anchor_artifact_spelling_fill;
-- legion-envoy-v@RELEASE@ stopped using meaning_vectors_stale_sweep.
-- squawk-ignore ban-drop-table
drop table public.meaning_vectors_stale_sweep;
-- legion-envoy-v@RELEASE@ stopped using workflow_step_fill.
-- squawk-ignore ban-drop-table
drop table public.workflow_step_fill;
-- legion-envoy-v@RELEASE@ stopped using session_projects_filled.
-- squawk-ignore ban-drop-table
drop table public.session_projects_filled;
