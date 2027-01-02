-- Drops merge_group_cancel_events: what GitHub reported of each merge group, from which
-- Dispatch decided whether to cancel its runs. Dispatch no longer cancels a run of GitHub's merge queue.
--
-- Nothing else goes with it: no view, trigger or function names it, and no foreign key reaches it. It waits for its one
-- lock for 3 s at most.
--
-- No .down.sql: no release at or above the rollback floor reads or writes this table.
set local lock_timeout = '3s';

-- legion-envoy-vNEXT stopped using merge_group_cancel_events.
-- squawk-ignore ban-drop-table
drop table public.merge_group_cancel_events;
