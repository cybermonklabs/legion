-- 20270102050001_drop_issue_role_holders.up.sql
--
-- issue_role_session_holders holds who holds a role on an issue. No row moves: a holder that stands in issue_role_holders
-- alone was replaced after servers stopped writing that table, so it holds the role no more.
--
-- The table points to issues, so its drop takes ACCESS EXCLUSIVE on issues too, for a catalog-only change. At each try the
-- migration first waits half a second at most for issues alone, and then does not wait for the table that goes. So a read or
-- write of an issue queues behind it for half a second at most, and the runner tries again where another transaction holds
-- either.
--
-- The two functions that go ran for the triggers of this table alone. issue_role_holders_revise() stays: the triggers of
-- issue_role_session_holders run it.
--
-- No .down.sql: no release at or above the rollback floor uses the table, but for its step of the key fill, which the file
-- before this one ends.
set local lock_timeout = '500ms';
lock table public.issues in access exclusive mode;
lock table public.issue_role_holders in access exclusive mode nowait;
-- legion-envoy-v90.0.0 stopped using issue_role_holders.
-- squawk-ignore ban-drop-table
drop table public.issue_role_holders;
-- squawk-ignore ban-drop-function
drop function public.role_holders_mirror();
-- squawk-ignore ban-drop-function
drop function public.issue_role_holders_row_security_stamp();
