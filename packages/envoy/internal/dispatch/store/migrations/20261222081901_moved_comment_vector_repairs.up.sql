-- 20261222081901_moved_comment_vector_repairs.up.sql
--
-- moved_comment_vector_repairs queues the moved posts whose copies in moved_comment_vectors
-- (20261221163023) a repair writes again from embeddings, as meaning_vectors_owner_repairs
-- (20261212052520) queues the owners of meaning_vectors:
--
--   comment_id   the moved post, a comment's id.
--   queued_at    when its row was queued; it can come before the commit of the transaction that
--                queued it.
--   seen_at      when a repair pass first saw the row committed; the pass repairs a row only once
--                every transaction older than that has ended.
--
-- The attach of a project's partition of moved_comment_vectors queues each comment whose copies
-- it moves out of the default partition, since a copies trigger planned before the attach commits
-- can still write against the default partition after the rows move. The table names no message,
-- and no message table is read to fill it.
--
-- Creating a table and its index locks nothing another transaction can see. The release before
-- this one neither reads nor writes it. Rolling back past it is an image rollback alone.
set local lock_timeout = '500ms';

create table moved_comment_vector_repairs (
  id bigint generated always as identity primary key,
  comment_id uuid not null,
  queued_at timestamptz not null default clock_timestamp(),
  seen_at timestamptz
);
create index moved_comment_vector_repairs_seen_idx on moved_comment_vector_repairs (seen_at, id);
