-- replaces: 0117_architecture_sources_per_repo.up.sql sha256:c5994ab4b5b10342c3dff500716de149c9ece176aaacdbf5894a099f58b5a26d
-- replaces: 0117_architecture_sources_per_repo.up.sql sha256:0addd907cd393b4108905798827c9caa5dfcb1fe14715f31ea92d6b0104b8519
-- replaces: 0117_architecture_sources_per_repo.up.sql sha256:9ee587c84c3e441e37232e6d48ed9ab413b6eeafc733bd46501893cbe1fb6800
-- replaces: 0117_architecture_sources_per_repo.up.sql sha256:a1f68f6ff1d607226ec2f4d45d97e55c5653d0e6c40464ac54e985cb4bae85d6
--
-- 0117_architecture_sources_per_repo.up.sql — a project imports its components from more than one
-- repository.
--
-- An architecture source was one row per project (0036). It becomes one row per repository of a
-- project: id names the source within its project, and a repository is a source of a project at
-- most once, so saving it again changes its branch. Every component records the source that
-- projects it, so one source's import replaces only its own components and deleting a source
-- deletes its components (component_depends follows by its cascade, 0037). Component ids stay
-- project-wide: (project_key, id) is still the components key, which issue attachments, references
-- and the graph_edges view read unchanged.
--
-- Existing rows keep their meaning without a rewrite. id is added with the constant default 0, so
-- every existing source reads 0 from the catalog's missing value; the default is then dropped and
-- the column made an identity starting at 1, so a source added later gets 1, 2, ... and never
-- meets 0. components.source_id is added the same way: every existing component reads 0, its
-- project's one existing source, and the default is dropped so every later write names its
-- source. The foreign key validates every component against a source of its project: only a
-- component written by direct SQL can lack one (the importer writes components under its source's
-- row lock, and the delete route removes them with the source).
--
-- This is a stop-the-world migration
-- (`internal/dispatch/store/README.md`): the earlier release's save
-- upserts on (project_key) alone, which no unique index matches once this commits, and its
-- importer replaces every component of a project from one source row. It is deployed with no
-- server of the earlier release running, and a failed deploy recovers forward.
--
-- Both tables are taken in ACCESS EXCLUSIVE first, the source before its components as the
-- importer orders them, since each ALTER below takes that lock anyway and taking them one by one
-- could upgrade a lock a reader already shares.
--
-- The primary key of `architecture_sources` moves from `(project_key)` to `(project_key, id)`, with
-- a unique index on `(project_key, repo)`. The `components` foreign key on `(project_key,
-- source_id)` cascades on delete. The source-before-component locks are held to commit.
-- This query counts components whose project has no source:
--
--     select count(*) from components c
--     where not exists (select 1 from architecture_sources s where s.project_key = c.project_key);
--
-- If that count is nonzero, delete those orphaned rows on the release still serving before
-- deploying, then deploy again:
--
--     delete from components c
--     where not exists (select 1 from architecture_sources s where s.project_key = c.project_key);
--
-- Deploy `0117` with no server of the earlier release running, and never start a release older than
-- `0117` over it again. A deployment still on a release before it crosses it once with Dispatch
-- stopped, before it runs more than one replica. The last migration that required a stop was a
-- later release's `20261111210103_projects_default_assignee_not_null`, and every release after it
-- could roll.
-- Stop the earlier release, or scale it to zero, before the new release boots and migrates.
-- `envoy-infra:gcp:Dispatch` uses a Kubernetes Deployment with `strategy: Recreate` at its default
-- one replica; scale a deployment running more than one replica to zero first because it rolls. The
-- Compose auto-deployer (`deploy/scripts/autodeploy.sh`) replaces the old `dispatch` container
-- rather than running both builds together.
--
-- Boot did not refuse the incompatible schema (`internal/pgmigrate`):
--
-- - The earlier release's source save answered `500` because its `on conflict (project_key)` target
--   no longer had a matching unique index.
-- - The earlier importer used whichever source row Postgres returned first. When the model changed,
--   it deleted every component of the project and inserted the chosen source's components without
--   `source_id`, which has no default. A model holding a component failed on the not-null column
--   and rolled back; the failure record wrote the error onto every source row of the project. A
--   model holding none (no file in the branch's `.dispatch/architecture/`) committed the delete,
--   and all the project's components were gone.
-- - The earlier delete removed every source and component of the project.
lock table architecture_sources, components in access exclusive mode;

alter table architecture_sources add column id bigint not null default 0;
alter table architecture_sources alter column id drop default;
alter table architecture_sources alter column id add generated by default as identity (start with 1);
alter table architecture_sources drop constraint architecture_sources_pkey;
alter table architecture_sources add primary key (project_key, id);
create unique index architecture_sources_project_repo on architecture_sources (project_key, repo);

alter table components add column source_id bigint not null default 0;
alter table components alter column source_id drop default;
alter table components add constraint components_source_fkey
  foreign key (project_key, source_id) references architecture_sources (project_key, id) on delete cascade;
-- The foreign key's cascade, the importer's per-source delete and the per-source count read a
-- source's components; without this index each scans every component of the project.
create index components_source on components (project_key, source_id);
