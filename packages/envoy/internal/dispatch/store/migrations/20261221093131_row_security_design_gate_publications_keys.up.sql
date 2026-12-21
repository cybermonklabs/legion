-- Install the key constraints without validating the existing heap under the DDL lock.
alter table public.design_gate_publications add constraint design_gate_publications_project_key_present check (project_key is not null) not valid;
