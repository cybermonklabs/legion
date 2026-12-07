-- 20261207024211_document_nodes_owed_seed.up.sql
-- Owes the orphan sweep (graphcensus.OrphanedDocumentNodes) every orphaned document node that
-- stands when this release is deployed: a node of kind artifact that is not gone, at an issue's
-- address, with no artifacts row at that address, the predicate the sweep tests
-- (graphcensus' orphanedDocumentNode). 20261207024210's trigger owes the sweep each address a
-- delete removes from then on; a removal by the release before this one that ran before that
-- trigger, after this build's tick wrote the node, left the node live behind no row, and no
-- trigger saw it.
--
-- It runs after the trigger's migration, so no removal is between a seed that has read the store
-- and a trigger that has not begun: a removal during its run is owed by 20261207024210's trigger,
-- and an address both owe is owed once. It keeps a row the trigger wrote as it stands (`do
-- nothing`), where the trigger owes an owed address again (`do update`): the trigger moves
-- enqueued_at so that a sweep reading the row meanwhile leaves it, and no sweep reads the queue
-- while this runs, since every process of a build that reads it applies the migrations before it
-- serves. A migration of its own, so the trigger's lock of artifacts is not held while it reads:
-- it takes ACCESS SHARE on graph_nodes, artifacts and issues, which it reads, and ROW EXCLUSIVE on
-- document_nodes_owed, which it writes, so no writer of the tables it reads waits for it. It reads
-- the document nodes once, through graph_nodes' primary key on (kind, id), and probes artifacts'
-- unique key on ref_key and issues' key for each. The pre-deploy census counts only
-- document_nodes_owed among the tables it touches (pgmigrate.TouchedTables: a table it only reads
-- is left out), which holds no row at deploy.
insert into document_nodes_owed (ref_key)
select n.id from graph_nodes n
where n.kind = 'artifact' and n.state <> 'gone'
  and not exists (select 1 from artifacts a where a.ref_key = n.id)
  and exists (select 1 from issues i where i.key = split_part(n.id, '/', 1))
on conflict (ref_key) do nothing;
