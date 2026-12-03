-- 20261203080541_pull_request_deploys.up.sql
--
-- The deploy that shipped each merged pull request (dispatch://INFRA-7389, R1): the first deploy of
-- the pull request's repository whose commit holds its merge commit, whatever the times.
--
--   pull_request_deploys
--                      one row per pull request: repo, its owner/name in lower case, as deploys
--                      keys a repository, and number; merge_sha, the merge commit the reconcile's
--                      attribution step asked about; deploy_id, the first deploy, in order of
--                      deployed_at then id, whose commit holds it (commit_holds); attributed_at,
--                      when the step found it. Dispatch never updates or deletes a row: a later
--                      deploy, a rollback among them, changes no attribution
--                      (delivery.Reconcile.reconcileDeployAttribution). Every reader of a pull
--                      request's deploy reads this table: the delivery view, the measures, the
--                      waiting line and the issue.deployed event.
--   pull_request_deploys_deploy
--                      the pull requests one deploy shipped.
--
-- The table is new and holds no row; a pull request merged before this release reads waiting until
-- the step reaches it, oldest merge first. The release before this one neither reads nor writes
-- it, and reads the time rule it replaces. The census answers 0.
--
-- The way back is an image rollback alone. By hand, with no process of this release serving:
--
-- drop table pull_request_deploys;
-- delete from schema_migrations where version = 20261203080541;
create table pull_request_deploys (
    repo text not null,
    number integer not null,
    merge_sha text not null,
    deploy_id bigint not null references deploys (id),
    attributed_at timestamptz not null default now(),
    primary key (repo, number)
);
create index pull_request_deploys_deploy on pull_request_deploys (deploy_id);
