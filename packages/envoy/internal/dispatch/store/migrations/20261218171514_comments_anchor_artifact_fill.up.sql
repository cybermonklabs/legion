-- 20261218171514_comments_anchor_artifact_fill.up.sql
--
-- The boot's fill of comments.anchor_artifact_id (20261218171513) for the comments stored before
-- its trigger went live (dispatch://INFRA-7293, the architect's D6): its cursor row and the
-- function one batch of it runs (store.FillCommentAnchorArtifacts). It is a migration apart from
-- 20261218171513, whose statements are catalog-only, so that one holds its ACCESS EXCLUSIVE lock
-- on comments for its catalog writes alone; this one touches no table but the one it creates.

-- The fill's keyset cursor, as one row: the highest comment id the fill has passed, in
-- comments_pkey's order, null before its first batch. The fill is owed while the row is there,
-- and its last batch, the one that finds no comment above the cursor, deletes it, so a boot after
-- the fill has finished reads one empty table and stops. As 20261218171501's cursor is, it is
-- inserted here whatever comments holds: a database created empty owes a fill of nothing, which
-- its first boot's one batch finds and deletes.
create table comments_anchor_artifact_fill (
  singleton boolean primary key default true check (singleton),
  id uuid
);
insert into comments_anchor_artifact_fill default values;

-- comments_anchor_artifact_fill_batch is one batch of the boot's fill: it takes the next `size`
-- comment ids above the cursor in comments_pkey's order, sets anchor_artifact_id on those of them
-- whose column is not their anchor's artifact_id, moves the cursor to the last id it took and
-- answers how many it took. A batch that finds no comment above the cursor deletes the row and
-- answers 0, and so does a batch that finds no row, the fill being done.
--
-- The cursor row is read `for update`, so two processes filling at once take different batches.
-- The update writes the value from the row it updates and only where the column differs, so a
-- comment whose anchor a writer changed while the batch ran is read again as that writer left it
-- (an update that meets a row another transaction changed waits for it, then tests and writes the
-- committed row), and is skipped where the trigger already kept it; a batch run twice writes
-- nothing the second time.
--
-- It sets no column but anchor_artifact_id, which no trigger on comments lists, so of those
-- triggers only comments_watermark (20261106020619) runs for its rows: the constraint trigger with
-- no column list, deferred to the commit, that raises the old row's list and the new row's list,
-- one list twice. So a batch that updates N comments of one issue raises that issue's
-- comment_watermarks.seq 2N times at its commit; it holds those comments' rows from its update and
-- the counter row from its commit's first raise, each to its commit, and a comment write that
-- meets either waits for the batch, which is why the boot's batches are small
-- (store.CommentAnchorArtifactFillBatch). A reader of the list sees one new validator for each
-- committed batch that touched it, so an older pod's kept answer of that list is built again once
-- per such batch; nothing stale is served.
create function comments_anchor_artifact_fill_batch(size integer) returns integer language plpgsql as $$
declare
  passed uuid;
  batch uuid[];
begin
  select id into passed from comments_anchor_artifact_fill for update;
  if not found then
    return 0;
  end if;
  if passed is null then
    select array_agg(taken.id order by taken.id) into batch
      from (select c.id from comments c order by c.id limit size) taken;
  else
    select array_agg(taken.id order by taken.id) into batch
      from (select c.id from comments c where c.id > passed order by c.id limit size) taken;
  end if;
  if batch is null then
    delete from comments_anchor_artifact_fill;
    return 0;
  end if;
  update comments c set anchor_artifact_id = c.anchor->>'artifact_id'
   where c.id = any(batch) and c.anchor_artifact_id is distinct from c.anchor->>'artifact_id';
  update comments_anchor_artifact_fill set id = batch[cardinality(batch)];
  return cardinality(batch);
end;
$$;
