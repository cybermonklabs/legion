-- 20261210120000 adds five nullable columns with no default to issue_resolved and creates
-- functions: no existing row is read, refused or rewritten. Rows stored before it keep their copies
-- null until the boot fill (store.FillIssueResolvedValues) writes them, outside every migration.
select 0;
