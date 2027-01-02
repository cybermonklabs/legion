-- Run by hand only when no process of this release serves. The previous release reads no size
-- facts. The drop and version deletion share one transaction so the next upgrade adds the columns
-- again. Dropping the columns holds ACCESS EXCLUSIVE for the catalog write.
do $$
begin
    alter table doc_guarded_ranges
        drop column waiting_deletes,
        drop column repeated_bytes,
        drop column hidden_bytes,
        drop column visible_bytes,
        drop column text_growth;
    delete from schema_migrations where version = 20270101211000;
end
$$;
