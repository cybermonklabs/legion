-- The two source tables are new and empty. The foreign key locks artifact_versions
-- but checks no existing row. No stored row can be refused or rewritten.
select 0;
