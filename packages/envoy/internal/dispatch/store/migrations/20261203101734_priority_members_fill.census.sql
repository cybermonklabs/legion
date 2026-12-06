-- 20261203101734 creates priority_members_fill and inserts its single progress row: it touches no
-- existing table, reads no existing row and rewrites none. The fill whose progress that row records
-- runs at boot in committed batches outside every migration transaction (store.FillPriorityMembers).
select 0;
