-- Rollback of 20261223070200_search_records_degraded: it drops degraded and degraded_cause from
-- search_records, and their checks with them, so the table stands as it did before. The marks the
-- records held are lost. Run it only with no process of that release serving, since that release's
-- insert names both columns. The drop takes ACCESS EXCLUSIVE on search_records until the
-- transaction ends, and rewrites no row.
alter table search_records drop column degraded_cause, drop column degraded;
