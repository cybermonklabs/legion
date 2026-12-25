-- pgmigrate:non-transactional
-- The pull requests one deploy shipped, read by the delivery measures and checked when a deploy
-- row is deleted.
create index concurrently if not exists delivery_pull_requests_deploy
    on delivery_pull_requests (deploy_id) where deploy_id is not null;
