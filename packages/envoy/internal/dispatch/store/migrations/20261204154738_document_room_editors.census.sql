-- Both tables are new and empty, including when the editor table's index and artifact reference
-- are created, and its triggers run only on later writes. The registration table has no foreign
-- key, and no statement names server_processes. No stored row can be refused or rewritten.
select 0;
