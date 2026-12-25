-- 20261225070014_comment_anchor_artifacts_fill.up.sql
--
-- The comment-anchor-artifacts-fill release pass's fill of comment_anchor_artifacts
-- (20261225070013), which envoy-dispatch migrate or a step-off boot runs, for the comments stored
-- before its triggers went live: its cursor row and the function one batch of it runs
-- (store.FillCommentAnchorArtifacts). It touches no table but the one it creates.

-- The fill's keyset cursor, as one row: the highest comment id the fill has passed, in
-- comments_pkey's order, null before its first batch. The fill is owed while the row is there,
-- and its last batch, the one that finds no anchored comment of an issue above the cursor, deletes
-- it, so a run of the pass after the fill has finished reads one empty table and stops. As
-- 20261225070001's cursor is, it is inserted here whatever comments holds: a database created empty
-- owes a fill of nothing, which the pass's first run finds and deletes in one batch.
create table comment_anchor_artifacts_fill (
  singleton boolean primary key default true check (singleton),
  id uuid
);
insert into comment_anchor_artifacts_fill default values;

-- comment_anchor_artifacts_fill_batch is one batch of the pass's fill: it takes the next `size`
-- ids above the cursor, in comments_pkey's order, of the comments of an issue whose anchor names a
-- document, writes the row of each that is still one where the table does not hold that row as it
-- is, moves the cursor to the last id it took and answers how many it took. A batch that finds no
-- such comment above the cursor deletes the row and answers 0, and so does a batch that finds no
-- row, the fill being done.
--
-- The cursor row is read `for update`, so two processes filling at once take different batches.
-- The batch takes its comments' rows `for share` before it reads what it writes, which waits for a
-- writer that holds one and then reads the row that writer committed, and holds back every later
-- update and delete of them until the batch commits: so the row it writes is the comment as it
-- stands, never one a writer changed after the batch read it, whose own trigger then wrote the
-- comment's row as it now stands, or deleted it. A batch run twice writes nothing the second time.
-- It writes no row of comments, so no trigger on comments runs for it.
create function comment_anchor_artifacts_fill_batch(size integer) returns integer language plpgsql as $$
declare
  passed uuid;
  batch uuid[];
begin
  select id into passed from comment_anchor_artifacts_fill for update;
  if not found then
    return 0;
  end if;
  if passed is null then
    select array_agg(taken.id order by taken.id) into batch
      from (select c.id from comments c
             where c.issue_key is not null and c.anchor->>'artifact_id' is not null
             order by c.id limit size) taken;
  else
    select array_agg(taken.id order by taken.id) into batch
      from (select c.id from comments c
             where c.id > passed and c.issue_key is not null and c.anchor->>'artifact_id' is not null
             order by c.id limit size) taken;
  end if;
  if batch is null then
    delete from comment_anchor_artifacts_fill;
    return 0;
  end if;
  with locked as materialized (
    select c.id, c.issue_key, c.anchor->>'artifact_id' as artifact_id, c.created_at
      from comments c
     where c.id = any(batch)
     order by c.id
       for share
  )
  insert into comment_anchor_artifacts as kept (comment_id, issue_key, artifact_id, created_at)
  select locked.id, locked.issue_key, locked.artifact_id, locked.created_at
    from locked
   where locked.issue_key is not null and locked.artifact_id is not null
  on conflict (comment_id) do update
    set issue_key = excluded.issue_key, artifact_id = excluded.artifact_id, created_at = excluded.created_at
    where (kept.issue_key, kept.artifact_id, kept.created_at)
          is distinct from (excluded.issue_key, excluded.artifact_id, excluded.created_at);
  update comment_anchor_artifacts_fill set id = batch[cardinality(batch)];
  return cardinality(batch);
end;
$$;

-- The read role dispatch_reader reads a table a migration adds only once that migration grants it
-- the table's columns by name, and never a credential (store's dispatch_reader_test.go); a
-- deployment whose migration login cannot make roles makes the role first.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    create role dispatch_reader nologin;
  end if;
exception when duplicate_object or unique_violation then
  null;
end
$$;
grant select (singleton, id) on comment_anchor_artifacts_fill to dispatch_reader;
