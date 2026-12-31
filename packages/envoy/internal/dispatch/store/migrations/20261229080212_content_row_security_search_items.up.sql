-- The stored keys of search_items are stamped from here on. One table alone can wait for its writers.
set local lock_timeout = '1500ms';
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "id", "kind", "owner", "parties", "subject_project", "target_owner_required", "target_parties", "target_project_keys" on public.search_items for each row execute function public.search_items_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.search_items for each row when (((old.subject_project is null and old.owner is null) or old.target_project_keys is null) and ((new.subject_project is null and new.owner is null) or new.target_project_keys is null)) execute function public.search_items_row_security_stamp();
-- control: an edit by hand that the renderer does not make
-- replaces: 20261229080212_content_row_security_search_items.up.sql sha256:c6afbebe5f33377b9d8fb9111e83398517999008bd8510bfaa1852339c7afaf3
