-- replaces: 20261217042125_handoffs_step_session.up.sql sha256:e5b8b6d6d5eaf862839a0e09d53c5ab8f581873b67a422eaf777a2814ce69b57
-- replaces: 20261217042125_handoffs_step_session.up.sql sha256:f58e60382cc308385a52a3ead1f43e3b5c41931ae3aaf478bbbd538a8d832e7f
-- The way back is an image rollback alone: the release before reads neither the column nor the
-- check, and a handoff it writes leaves the column null. To drop them by hand, after no serving
-- release writes the column:
--   alter table handoffs drop constraint handoffs_step_session_check;
--   alter table handoffs drop column step_session;
--   delete from schema_migrations where version = 20261217042125;
-- That loses which session each daemon-written handoff reports, which nothing else holds. With the
-- version row deleted, the next boot of a release that carries this migration adds the column
-- again, empty, so those handoffs then read as written by the daemon for no named step.
alter table handoffs add column step_session text;
alter table handoffs add constraint handoffs_step_session_check check (step_session is null or btrim(step_session) <> '') not valid;
