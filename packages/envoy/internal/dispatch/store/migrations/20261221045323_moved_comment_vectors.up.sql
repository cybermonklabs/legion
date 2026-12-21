-- 20261221045323_moved_comment_vectors.up.sql
--
-- moved_comment_vectors holds a copy of each window of a moved post that holds a vector and a
-- project: each comment_block row of embeddings that embeddings.moved marks (20261221045322), so
-- the search by meaning of the moved posts reads this table and no embeddings row. Each copy holds
-- the window's vector and what a hit reads of it:
--
--   project_key, id   the window's project and id, the key.
--   comment_id        the window's comment, the uuid of its owner key.
--   covers            the blocks the window covers, which a hit's blocks seen and the pick of the
--                     covered block read.
--   model, embedded_at, embedded_hash, content_hash, embedding   the window's own.
--
-- The table is partitioned by project, as meaning_vectors is, so a search of one project reads its
-- partition alone. This migration makes the partition of each project that exists now, named
-- moved_comment_vectors_p_<project> by moved_comment_vectors_partition_name as
-- meaning_vectors_partition_name names meaning_vectors' own, and a default partition, all empty; a
-- background pass makes the partitions of the projects made later. The copies are written by the
-- triggers of 20261221045324, made in the next migration and in place before any mirror migration
-- can write a comment window from a message.
--
-- There is no foreign key to comments, as meaning_vectors, search_items and search_text_versions
-- have none: one would take SHARE ROW EXCLUSIVE on comments here and at each attach of a
-- partition, and a row lock on each comment a copy names.
--
-- So this migration takes only the new table's locks: creating a table, its partitions and a
-- function locks no relation another transaction can see, and the read of projects takes ACCESS
-- SHARE, which no write waits on. The release before this one neither reads nor writes the table.
-- Rolling back past it is an image rollback alone.
set local lock_timeout = '500ms';

create table moved_comment_vectors (
  project_key text not null,
  id text not null,
  comment_id uuid not null,
  covers text[],
  model text not null,
  embedded_at timestamptz,
  embedded_hash text,
  content_hash text not null,
  embedding vector(1536) not null,
  primary key (project_key, id)
) partition by list (project_key);

create function moved_comment_vectors_partition_name(p_key text) returns text
language sql immutable strict parallel safe as $$
  select 'moved_comment_vectors_p_' || pg_catalog.lower(p_key)
$$;

do $$
declare
  v_key text;
begin
  for v_key in select key from projects order by key loop
    execute format('create table %I partition of moved_comment_vectors for values in (%L)',
      moved_comment_vectors_partition_name(v_key), v_key);
  end loop;
end $$;

create table moved_comment_vectors_default partition of moved_comment_vectors default;
