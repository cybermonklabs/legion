-- pgmigrate:non-transactional
-- A report for a check-in's due time finds the report that stands for that due time, and no two
-- comments that are not deleted hold the report of one check-in and due time.
create unique index concurrently if not exists comments_check_in_report_due
    on public.comments (check_in_id, check_in_due_at) where check_in_id is not null and deleted_at is null;
