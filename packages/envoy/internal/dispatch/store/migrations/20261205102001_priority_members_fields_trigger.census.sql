-- 20261205102001 creates the deferred constraint trigger on issues that keeps the fields
-- 20261205102000 stores on priority_members: it reads no existing row, refuses none and rewrites
-- none. Rows whose fields an update changed before the trigger existed are recomputed by the boot
-- pass (store.FillPriorityMembersFields) whose progress row 20261205102002 creates.
select 0;
