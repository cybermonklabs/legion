-- 20261206095643 creates the deferred constraint trigger on issues that keeps the rank
-- 20261206095642 stores on priority_members: it reads no existing row, refuses none and rewrites
-- none. Rows whose rank a write changed before the trigger existed are written by the boot pass
-- (store.FillPriorityMembersOrder) whose progress row 20261206095644 creates.
select 0;
