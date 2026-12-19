-- 20261218235050_backlink_counts_ask_blocks_triggers.up.sql: the marking triggers of ask_blocks,
-- one of the twelve relations the ask's kept inbound count reads (20261218235047_backlink_counts
-- gives the design).
--
-- Each of the twelve has its triggers in a migration of its own, 20261218235048 to 20261218235059
-- in the alphabetical order of the relations, so no migration transaction holds one of those
-- tables' locks while it waits for another's. Every statement here is a `set`, an `alter table ...
-- add constraint ... not valid` (below), a `create trigger` or an `alter table ... enable always
-- trigger`, each of which locks ask_blocks alone and reads no row, under a 500 ms `lock_timeout`,
-- shorter than deadlock_timeout, so the migration gives up first, applying nothing, and the runner
-- applies it again. A `create trigger` or an `enable always trigger` takes SHARE ROW EXCLUSIVE,
-- which waits for writers only, never for readers.
--
-- The triggers fire in every session, session_replication_role = replica included (ENABLE ALWAYS):
-- a write that passed them would leave an ask's kept count stale with no mark, so the count's
-- storage identity (refs' keptCountStorage) is empty while any of them is in another mode.
set local lock_timeout = '500ms';

-- A part's node id names its ask (`ask/<ask id>#<block id>`), as refs' item block index writes
-- it, so a link to a part marks that ask from the link's own row (backlink_ask_of_part) and needs
-- no read of ask_blocks, which a row committed at the same moment would escape. This constraint
-- refuses a row written otherwise. NOT VALID reads no row already there; `add constraint` takes
-- ACCESS EXCLUSIVE on ask_blocks for as long as its catalog write takes, under the same 500 ms
-- lock_timeout, and backlink_mark_links still reads ask_blocks for a row written before it.
alter table public.ask_blocks add constraint ask_blocks_node_names_its_ask
  check (node_id = 'ask/' || ask_id::text || '#' || block_id) not valid;

create trigger backlink_mark_ask_blocks_insert after insert on public.ask_blocks
  referencing new table as new_rows
  for each statement execute function public.backlink_mark_ask_blocks();
create trigger backlink_mark_ask_blocks_update after update on public.ask_blocks
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.backlink_mark_ask_blocks();
create trigger backlink_mark_ask_blocks_delete after delete on public.ask_blocks
  referencing old table as old_rows
  for each statement execute function public.backlink_mark_ask_blocks();
create trigger backlink_mark_ask_blocks_truncate before truncate on public.ask_blocks
  for each statement execute function public.backlink_mark_truncate();
alter table public.ask_blocks enable always trigger backlink_mark_ask_blocks_insert;
alter table public.ask_blocks enable always trigger backlink_mark_ask_blocks_update;
alter table public.ask_blocks enable always trigger backlink_mark_ask_blocks_delete;
alter table public.ask_blocks enable always trigger backlink_mark_ask_blocks_truncate;
