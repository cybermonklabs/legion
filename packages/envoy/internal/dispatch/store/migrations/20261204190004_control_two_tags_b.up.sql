-- owner: issues
-- A planted control of INFRA-7373's c-migration-lint, on a scratch branch that never merges:
-- one of two contract migrations under two tags.
alter table issues add column scratch_note_b text;
-- contract: legion-envoy-v35.87.0
-- squawk-ignore ban-drop-column
alter table issues drop column scratch_note_b;
