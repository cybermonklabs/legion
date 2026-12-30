-- The stored keys of document_block_versions are stamped from here on. One table alone can wait for its writers.
set local lock_timeout = '1500ms';
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key" on public.document_block_versions for each row execute function public.document_block_versions_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.document_block_versions for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.document_block_versions_row_security_stamp();
