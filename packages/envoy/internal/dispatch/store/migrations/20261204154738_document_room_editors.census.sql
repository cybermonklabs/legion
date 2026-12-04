-- The editor table is empty, including when its index and artifact reference are created.
-- The constant default adds a capability column without rewriting server_processes, and the
-- triggers run only on later writes. No stored row can be refused or rewritten.
select 0;
