-- 20261203101732 creates priority_members, its index, its recompute function and its deferred
-- constraint triggers on issues and priority_tuples: it reads no existing row, refuses none and
-- rewrites none. Rows written before the triggers existed are filled by the boot pass
-- (store.FillPriorityMembers) whose progress row 20261203101733 creates.
select 0;
