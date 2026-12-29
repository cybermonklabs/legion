-- Run by hand only when no process of this release serves. The previous release takes every range
-- for one that a stored row holds, so the ranges that senders keep are deleted first. The drop and
-- version deletion share one transaction so the next upgrade adds the columns again. Dropping the
-- columns holds ACCESS EXCLUSIVE for the catalog write.
do $$
begin
    delete from doc_guarded_ranges where owed;
    alter table doc_guarded_ranges
        drop column owed,
        drop column original;
    delete from schema_migrations where version = 20261229201500;
end
$$;
