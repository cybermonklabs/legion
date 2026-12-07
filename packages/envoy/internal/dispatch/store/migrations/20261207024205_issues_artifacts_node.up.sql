-- 20261207024205_issues_artifacts_node.up.sql
--
-- issues and artifacts learn the address of the node they hold, as document_blocks, block_refs
-- and comments did in 20261109022248 and asks and ask_followers in 20261125163550. An issue and a
-- document are nodes of the store (kind `issue`, its id the issue's key; kind `artifact`, its id
-- the document's ref_key), and every writer of this release states the node in the transaction
-- that inserts the row (api's createIssueFrom, docs' QueueNewArtifact, the seed's writers). The
-- object pass (graphcensus.WriteOwedObjectNodes, which the block-index tick runs on each
-- process's first tick and once each objectPassInterval) finds the rows owed a node; before this
-- column it could tell them only by testing every issue and every document for its node, an
-- anti-join of the two tables to graph_nodes on every pass, 1.617 s at production-10x with
-- nothing to write (dispatch://INFRA-7740/spec R3).
--   node_kind      the `kind` of the row's node in graph_nodes: `issue` on issues, `artifact` on
--                  artifacts.
--   node_address   its `id` there: the issue's key, the document's ref_key.
--
-- A row whose node columns are null is a row whose node no writer named on it: a row written
-- before this release, or by a process of the release before it during a roll or after a
-- rollback, or by a fixture loader that no request reaches. The object pass reads exactly those
-- rows, through the partial indexes on null markers (20261207024206, 20261207024207): it states
-- the node of each one that has none, as it did before, and fills the marker of each whose own
-- node stands. A row whose node address moved, or whose node went, keeps no marker naming another
-- node: no write of this release moves an issue's key or project, or a document's ref_key, issue
-- or project, and the one removal of a document deletes its row.
--
-- Both columns are nullable and nothing fills either of them in this migration, so it rewrites
-- no row; the pass fills the rows written before it in its bounded batches. Each foreign key is
-- added NOT VALID, which reads no row: a composite foreign key is MATCH SIMPLE, which holds no row
-- where one of its columns is null, and both columns are added by the same statement and are null
-- in every row the tables hold, so a validation could only find what it cannot look at. Postgres
-- checks the key on every insert and update from the moment it exists, which keeps a row from
-- naming a node the store does not hold. 20261109022248 carries the measurement: 478 ms
-- validated against 2 ms NOT VALID over 2,000,000 rows.
--
-- The key is not deferrable, the default, so a write naming a node the store does not hold fails
-- inside the statement that writes the row, at the writer. Each writer writes the node before the
-- row that names it.
--
-- Each ALTER holds ACCESS EXCLUSIVE on its table, and SHARE ROW EXCLUSIVE on graph_nodes for its
-- key, for the rest of this one transaction, so the migration holds issues while it waits for
-- artifacts and graph_nodes. A live writer can take them in another order: an upload inserts its
-- document's row and then appends its event, which updates the issue's row, and every writer
-- writes nodes before rows. The half-second bound is 20261109022248's, for the reason it gives: a
-- lock this migration cannot take at once fails it with 55P03 having applied nothing, before
-- either side's deadlock check runs, and the runner applies it again
-- (pgmigrate.LockTimeoutAttempts), rather than holding every reader of issues behind it.
set local lock_timeout = '500ms';

alter table issues add column node_kind text, add column node_address text,
  add constraint issues_node foreign key (node_kind, node_address) references graph_nodes (kind, id) not valid;

alter table artifacts add column node_kind text, add column node_address text,
  add constraint artifacts_node foreign key (node_kind, node_address) references graph_nodes (kind, id) not valid;
