-- owner: issues
-- A planted control of INFRA-7373's c-migration-lint, on a scratch branch that never merges:
-- legion-envoy-v35.87.0 reads no column issues.scratch_note, so the contract leg of that tag must
-- pass.
alter table issues add column scratch_note text;
-- contract: legion-envoy-v35.87.0
-- squawk-ignore ban-drop-column
alter table issues drop column scratch_note;
