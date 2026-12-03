-- 20261116114515_message_nodes.up.sql
--
-- Side table of each message's node address and thread-recording marker, keeping zero ACCESS
-- EXCLUSIVE lock on messages or graph_nodes:
--   message_id         the message (messages.id), deleted with it on cascade;
--   node_kind          the `kind` of the row's node in graph_nodes, message;
--   node_address       its `id` there, the message's own id;
--   threads_recorded   true for every row this release writes (api's createStoredMessage,
--                      writeBroadcast and insertSessionReply, the seed), which recorded the
--                      message's participation, deliveries and user_threads rows, and a session's
--                      reply's clear of its root's Agent dismissals, in the transaction that wrote
--                      it (inboxwrite.Record), or, for a message whose row names no node, its
--                      user_threads rows and that clear alone, as the trigger bodies would have
--                      (inboxwrite's Write.Unstored); and true of a row an older build wrote past
--                      the store's bound once the backfill marks it, the triggers having recorded
--                      it when that build wrote it (graphcensus's pastBoundRowsPass).
--
-- The pair (node_kind, node_address) is the row's marker. A message whose row here names its node
-- is one whose writer stated its pointers in the store - replies_to, part_of, addressed_to and
-- broadcast_id - and who wrote it (graphstore.MessageFacts, graphstore.AuthorFacts), so
-- graph_edges answers its replies_to edges from the tuples (migration 20261126045001). A message an older
-- build inserts during a roll holds no row here, and its old arms answer it until the backfill
-- takes it once.
--
-- The triggers user_threads_message and user_agent_thread_dismissed_clear pass a message that
-- names its node or holds threads_recorded here (migrations 20261116160001 and 20261125053125),
-- and the root's drop of those triggers reads the same test: a message whose replies_to end is
-- past the store's address bound names no node, and without threads_recorded would stand unmarked
-- for good. Nothing else reads threads_recorded, so the root drops it with the triggers.
--
-- The foreign key on message_id is deferrable and initially deferred, so it is checked when the
-- transaction that writes the row commits, not when the row is written. That lets every writer
-- insert into message_nodes right before inserting into messages in the same transaction, so both
-- after-insert triggers on messages see the marker without dropping or recreating triggers on
-- messages. The foreign key to graph_nodes is NOT deferrable, so Postgres checks it inside the
-- insert into message_nodes, and the node is written before the row (api's planMessageNode).
--
-- messages_tuples_owed queues each message inserted by a build before this release (where
-- dispatch.store_marker_writer is not `on`), so the block-index tick's catch-up reads only owed
-- messages through messages_tuples_owed's primary key instead of scanning messages whole
-- (graphcensus's rollPasses, messagesQueued).
--
-- Creating these empty tables, the index message_nodes_address, and the trigger takes SHARE ROW
-- EXCLUSIVE on messages and graph_nodes for the foreign keys and trigger catalogue write, and ZERO
-- ACCESS EXCLUSIVE on either. Half a second bounds any lock wait, shorter than deadlock_timeout
-- (1 s by default), so a conflict fails with 55P03 having applied nothing and the runner applies it
-- again (pgmigrate.LockTimeoutAttempts).
set local lock_timeout = '500ms';

create table message_nodes (
  message_id uuid primary key references messages (id) on delete cascade deferrable initially deferred,
  node_kind text,
  node_address text,
  -- kept for one release: user-threads-triggers
  threads_recorded boolean not null default false,
  constraint message_nodes_node foreign key (node_kind, node_address) references graph_nodes (kind, id)
);

create index message_nodes_address on message_nodes (node_kind, node_address);

-- kept for one release: inbox-roll-catch-up
create table messages_tuples_owed (
  message_id uuid primary key references messages (id) on delete cascade
);

-- kept for one release: inbox-roll-catch-up
create function messages_tuples_owed_by_older_writer() returns trigger language plpgsql as $$
begin
  if current_setting('dispatch.store_marker_writer', true) is distinct from 'on' then
    insert into public.messages_tuples_owed (message_id) values (new.id) on conflict do nothing;
  end if;
  return null;
end;
$$;

-- kept for one release: inbox-roll-catch-up
create trigger messages_tuples_owed after insert on messages
  for each row
  when (current_setting('dispatch.store_marker_writer', true) is distinct from 'on')
  execute function messages_tuples_owed_by_older_writer();
