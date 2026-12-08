-- 20261208100001_object_nodes_owed_seed.up.sql
-- Queues in object_nodes_owed every issue and every document within the store's address bound
-- (graphstore.MaxAddressBytes, 1,024 bytes) that stands when this release is deployed, so the
-- block-index tick's object pass tests each once with its whole test of a row owed its node
-- (graphcensus' unmarked and unmarkedDocument): it writes the node of each one that owes it and
-- deletes its queue row, and deletes the queue row of each one that owes nothing
-- (graphcensus.WriteOwedObjectNodes). 20261208100000's triggers queue each row an insert writes
-- from then on.
--
-- It runs after the triggers' migration, so no insert is between a seed that has read the tables
-- and a trigger that has not begun: a row a build inserts during its run is queued by its trigger,
-- and a key both queue is queued once. It keeps a row the trigger wrote as it stands (`do
-- nothing`), where the trigger queues a queued key again (`do update`): no pass reads the queue
-- while this runs, since every process of a build that reads it applies the migrations before it
-- serves. A migration of its own, so the triggers' locks of issues and artifacts are not held while
-- it reads: it takes ACCESS SHARE on issues and artifacts, which it reads, and ROW EXCLUSIVE on
-- object_nodes_owed, which it writes, so no writer of the tables it reads waits for it. The
-- pre-deploy census counts only object_nodes_owed among the tables it touches
-- (pgmigrate.TouchedTables: a table it only reads is left out), which holds no row at deploy.
insert into object_nodes_owed (kind, key)
select 'issue', i.key from issues i
on conflict (kind, key) do nothing;

insert into object_nodes_owed (kind, key)
select 'artifact', a.ref_key from artifacts a where octet_length(a.ref_key) <= 1024
on conflict (kind, key) do nothing;
