-- 20261206010101 creates the three deferred constraint triggers on issues that keep the values
-- 20261206010100 stores on priority_members and delete a deleted issue's rows, and four immediate
-- triggers that set a transaction-local setting, and replaces the function of the trigger that
-- keeps session_titles: it reads no existing row, refuses none and rewrites none. Rows whose values
-- an update changed before the triggers existed are written by the boot pass
-- (store.FillPriorityMembersFields) whose progress row 20261206010102 creates.
select 0;
