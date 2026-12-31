-- replaces: 20261203080541_pull_request_deploys.up.sql sha256:657353a3f2a599fca819c1a7d760778412e491e0377707c2e881406c338e2f66
-- replaces: 20261203080541_pull_request_deploys.up.sql sha256:c5dc78255759f7a15859299379ada36b141f23cf3bfb3809ee6f4f29a976e7b6
-- The way back is an image rollback alone. By hand, with no process of this release serving:
--
-- drop index deploys_repository_deployed;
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
create index deploys_repository_deployed on deploys (lower(repo), deployed_at);
