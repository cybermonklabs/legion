-- A completed pass of the earlier table set cannot authorize the new copy. The extra progress
-- row also makes an earlier build's exact-table fill plan refuse to restart during this cutover.
-- Take the copy gate before the mark and reading rows, as arrivals and full passes do.
select pg_catalog.pg_advisory_xact_lock(1380995658, 0);
update public.rule_project_earlier_mark set generation = generation + 1, writing = false where singleton;
update public.rule_project_reading set reading = false where singleton;
insert into public.rule_project_fill (table_name) values ('artifact_deletions');
