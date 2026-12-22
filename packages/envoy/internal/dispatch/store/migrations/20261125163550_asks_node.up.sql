-- 20261125163550_asks_node.up.sql
--
-- asks and ask_followers learn the address of the node they project, as document_blocks,
-- block_refs and comments did in 20261109022248. An ask is a node of the store (kind `ask`, its
-- id the ask's own, which api's createAskFor, openApprovalAsk and docs' createAskBlock write
-- before the row), and from this release the store holds what the two tables held: the artifact an
-- ask is anchored to, owned by and part of, its answer, and the sessions that follow it. The rows
-- stay where they are and become the projection of those tuples, so each row says which node it
-- is the projection of.
--   node_kind      the `kind` of the row's node in graph_nodes: `ask` on both tables, since a
--                  follower row is a relation of the ask's node (followed_by), not a node of its own.
--   node_address   its `id` there: the ask's id.
--
-- A row whose node columns are null is a row no writer of this release stated in the store: a row
-- written before this release; a row a process of the release before wrote during a roll or after
-- a rollback; an ask row this release wrote unmarked because an address it would name is past the
-- store's bound (graphstore.AskPlaces.Fit, AddressFits); or a follower row whose ask has no node
-- yet or whose session is no node the store can key (asks.queueFollow). graph_edges' old arms over
-- the two tables answer such a row, and the store's own arm answers a row that names its node
-- (20261125163553), so the two columns are the marker the view decides each row by. The boot
-- step's backfill (graphcensus' asks and ask_followers batches) fills them for the rows written
-- before.
--
-- Both columns are nullable and nothing fills either of them in this migration, so it rewrites
-- no row. Each foreign key is added NOT VALID, which reads no row: a composite foreign key is
-- MATCH SIMPLE, which holds no row where one of its columns is null, and both columns are added
-- by the same statement and are null in every row the tables hold, so a validation could only
-- find what it cannot look at. Postgres checks the key on every insert and update from the
-- moment it exists, which is what keeps a row from naming a node the store does not hold.
-- 20261109022248 carries the measurement: 478 ms validated against 2 ms NOT VALID over 2,000,000
-- rows.
--
-- The key is not deferrable, the default, so a write naming a node the store does not hold fails
-- inside the statement that writes the row, at the writer.
--
-- Each ALTER holds ACCESS EXCLUSIVE on its table for the rest of this one transaction, so the
-- migration holds asks while it waits for ask_followers. Every writer takes the two in that same
-- order - an ask's row before its follower rows, in each create and in a follow, which reads the
-- ask first - so no writer closes a cycle with it over those two tables. Each foreign key also
-- locks graph_nodes SHARE ROW EXCLUSIVE, after its own table, and a writer of an ask, in this
-- release and in the release before, writes the ask's node before its row: it holds graph_nodes
-- while it waits for asks, and so can close a cycle with this migration. The bound this file sets
-- on its own lock waits (`set local lock_timeout`, below) is 20261109022248's, for the reason it
-- gives: it is shorter than deadlock_timeout's default, so this migration gives up first, before
-- either deadlock check runs. It fails with 55P03 having applied nothing, the writer finishes, and
-- the runner retries within its shared run budget (internal/pgmigrate/doc.go), rather than holding
-- every reader of asks and every writer of graph_nodes behind it.
-- replaces: 20261125163550_asks_node.up.sql sha256:da3bf18a516c849e5f5c16870107888bdb11354b2c6909052d86abe0171a7d76
-- replaces: 20261125163550_asks_node.up.sql sha256:1a6002d20d806388a4822248050ed850c85fef207e3208d390150769d218f403
set local lock_timeout = '500ms';

alter table asks add column node_kind text, add column node_address text,
  add constraint asks_node foreign key (node_kind, node_address) references graph_nodes (kind, id) not valid;

alter table ask_followers add column node_kind text, add column node_address text,
  add constraint ask_followers_node foreign key (node_kind, node_address) references graph_nodes (kind, id) not valid;
