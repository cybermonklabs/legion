-- 20261203101733 creates the deferred constraint trigger on priority_tuples that keeps
-- priority_members, and its trigger function: it reads no existing row, refuses none and rewrites
-- none. Facts written before the trigger existed are filled by the boot pass
-- (store.FillPriorityMembers) whose progress row 20261203101734 creates.
select 0;
