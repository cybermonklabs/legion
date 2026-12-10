-- 20261210200400_item_block_mark_owed.up.sql
-- The queue of comments and messages whose body starts with U+FEFF, owed a block index by this
-- build's split (refs.ItemBlockMarkOwed). Such a first character is the byte order mark the parser
-- drops before the first line, and this build's split gives it to no block: the first block starts
-- past it and its text holds no mark (itemblocks.Split). A build that gives the mark to the first
-- block stores that block's hash with the mark, so this build reads the item's rows as misaligned
-- with its body and the item as not indexed, and nothing else owes the item an index: its body is
-- unchanged, so the sum its state row records still matches and the owed arm passes it over
-- (refs.PlanItemIfOwed). The triggers of the two migrations after this one owe every such write
-- either build makes, and the seed after them owes the items already stored.
--
-- A queue of its own rather than owed_at or windows_owed_at on the state rows, or a row of a queue
-- an earlier build knows: a server of the release before drains each of those, so during a rolling
-- update it would index the item with the split it knows, clear the mark and leave the mark in the
-- first block for good. It knows nothing of this table, so a row here waits for a build that reads
-- it, which drains it only while no process of another build serves
-- (docs.Service.ReconcileBlockIndex).
--
-- Its own migration: it creates a table, an index and a function no trigger calls yet, so it takes
-- no existing table's lock, and the two trigger migrations after it each hold one table's own
-- (20261103205037's precedent).
create table item_block_mark_owed (
  kind text not null check (kind in ('comment', 'message')),
  id uuid not null,
  enqueued_at timestamptz not null default now(),
  primary key (kind, id)
);
-- The index the drain reads through, on the whole order it reads in (refs.ListOwed, `order by
-- enqueued_at, kind, id limit $1`): the seed gives every row it writes one enqueued_at, so an index
-- on that column alone would leave each tick sorting the whole of that tie group before its limit
-- could cut it.
create index item_block_mark_owed_enqueued on item_block_mark_owed (enqueued_at, kind, id);

-- The trigger function of the comments and messages triggers: the row's kind is the trigger's
-- argument, and a write that lands on a row already owed moves its enqueued_at, so a drain that
-- listed the earlier time leaves the row owed for its next pass (refs.StillOwed).
create or replace function item_block_mark_owe() returns trigger language plpgsql as $$
begin
  insert into item_block_mark_owed (kind, id, enqueued_at) values (tg_argv[0], new.id, now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;
