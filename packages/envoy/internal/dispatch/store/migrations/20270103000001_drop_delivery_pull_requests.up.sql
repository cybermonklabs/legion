-- 20270103000001_drop_delivery_pull_requests.up.sql
--
-- The table points to issues, so its drop takes ACCESS EXCLUSIVE on issues too, for a change of the catalog alone. At each
-- try the migration first waits half a second at most for issues alone, and then does not wait for the table that goes. So a
-- read or write of an issue queues behind it for half a second at most, and the runner tries again where another transaction
-- holds either.
--
-- No .down.sql: no release at or above the rollback floor reads or writes the table.
set local lock_timeout = '500ms';
lock table public.issues in access exclusive mode;
lock table public.delivery_pull_requests in access exclusive mode nowait;
-- legion-envoy-vRECORD-CODE stopped using delivery_pull_requests.
-- squawk-ignore ban-drop-table
drop table public.delivery_pull_requests;
