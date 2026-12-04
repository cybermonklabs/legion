-- 20261203101732 creates priority_members, its index, its lock and recompute functions and its
-- deferred constraint triggers on issues: it reads no existing row, refuses none and rewrites none.
-- Rows written before the triggers existed are filled by the boot pass (store.FillPriorityMembers)
-- whose progress row 20261203101734 creates.
select 0;
