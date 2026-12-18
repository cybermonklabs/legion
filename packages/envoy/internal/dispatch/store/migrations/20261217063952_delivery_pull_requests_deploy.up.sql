-- pgmigrate:non-transactional
-- 20261217063952_delivery_pull_requests_deploy.up.sql — the pull requests each deploy shipped,
-- built concurrently.
--
-- delivery_pull_requests_deploy on delivery_pull_requests (deploy_id) where deploy_id is not null
-- takes the place of pull_request_deploys_deploy for the reads that start at a deploy: the
-- timeline's earlier pull requests (delivery.earlierPullRequests), which read the pull requests the
-- window's deploys shipped through it, however long before the window they merged.
--
-- A concurrent build takes SHARE UPDATE EXCLUSIVE on delivery_pull_requests, which no read or write
-- of the table waits on, where a build in a transaction would hold off every write of it. It is
-- the one statement of this file because pgmigrate admits exactly one concurrent index build in a
-- non-transactional migration. A failed build leaves an INVALID index, which the runner drops
-- concurrently before it builds again (pgmigrate/nontransactional.go). Until it is built, the read
-- reads the same rows without it, more slowly. Rollback is an image rollback.
create index concurrently if not exists delivery_pull_requests_deploy
    on delivery_pull_requests (deploy_id) where deploy_id is not null;
