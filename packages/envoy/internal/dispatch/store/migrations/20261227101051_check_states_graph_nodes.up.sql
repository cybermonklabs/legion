-- A graph check has an issue and check address, but no Verification document.
alter table check_states alter column check_artifact_id drop not null;
