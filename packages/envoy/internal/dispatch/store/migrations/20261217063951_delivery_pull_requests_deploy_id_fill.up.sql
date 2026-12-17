-- 20261217063951_delivery_pull_requests_deploy_id_fill.up.sql
--
-- Copies each attribution pull_request_deploys stores to its pull request's
-- delivery_pull_requests.deploy_id (20261217063950), matched as every reader matched them: the
-- attribution's repository is the pull request's in lower case. A row inserted there since that
-- migration has been copied by pull_request_deploys_copy already, and the update leaves it alone.
--
-- A migration of its own, so the ACCESS EXCLUSIVE lock the ALTER before took is released before
-- this update runs: it takes ROW EXCLUSIVE on delivery_pull_requests and holds the lock of each row
-- it writes until the commit, so a write of one of those rows waits for it and no read does. It
-- writes one row for each attributed pull request of the delivery population, thousands of rows,
-- not millions (20261215043907's header), and each write's change trigger logs nothing, since it
-- ignores deploy_id. Rollback is an image rollback; the release before never reads the column.
--
-- The update locks the rows it writes in heap order, and the delivery pass's stored-attribution
-- write locks them in key order (delivery.lockWrittenDeliveryRows), so the two can wait on
-- each other. Postgres checks a session for a deadlock deadlock_timeout (1 s by default) after it
-- starts to wait, inside the runner's five-second bound, and a migration that fails with a deadlock
-- (40P01) is not run again. Half a second, shorter than deadlock_timeout, makes this update give up
-- first with a lock timeout (55P03), applying nothing, which the runner runs again after a pause
-- (pgmigrate.Locking.RetryLockTimeouts), as 0066 does.
set local lock_timeout = '500ms';

update delivery_pull_requests p set deploy_id = a.deploy_id
from pull_request_deploys a
-- CONTROL M-b: one pull request left out of the fill.
where a.repo = lower(p.repo) and a.number = p.number and a.number <> 2 and p.deploy_id is distinct from a.deploy_id;
