-- 20261221045315_embeddings_copy.up.sql
--
-- The one record of the background pass that copies the embeddings rows of moved posts from the
-- message side to the comment side, as meaning_vectors_fill (20261212052520) records its fill:
--
--   cursor   the last owner the pass copied, which its next batch resumes after; null before its
--            first batch.
--   ended    set by the batch that finds no owner past the cursor. The meaning index's gate reads
--            it, and so does the settle of the copy.
--   done     set once the pass has settled every copied row.
--
-- The table holds exactly one row (singleton), which this migration inserts, so a reader and the
-- pass read and update it and never insert it. Creating the table locks nothing another
-- transaction can see, and the insert writes the new table alone. The release before this one
-- neither reads nor writes it. Rolling back past it is an image rollback alone.
set local lock_timeout = '500ms';

create table embeddings_copy (
  singleton boolean primary key default true check (singleton),
  cursor text,
  ended boolean not null default false,
  done boolean not null default false
);
insert into embeddings_copy default values;
