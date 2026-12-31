-- 0033_tree_lifecycle.up.sql - each tree's durable admission and cleanup barrier. Claims and starts
-- bind the open epoch; a cleanup reservation refuses them until API-confirmed
-- release, and only a fresh root admission opens the next epoch. Keyed by the normalized project
-- token claims and runtime labels use (claim.ProjectToken), not the issue row's Dispatch key. The
-- project controller's claim (0032, tree '') belongs to no tree and binds no lifecycle.
--
-- Rolling back below this migration restores the dump taken before the upgrade and re-pins the
-- earlier release; work done under this release since the upgrade is not in the dump. Re-pinning
-- without the restore does not work. Once the release that carries this file has booted it has
-- applied 0033 through 0054, and the earlier release cannot read what they and it write: it
-- refuses an issue_suspend outbox row as an unknown kind (decodeOutboxJSON in
-- internal/record/outbox.go at legion-v10.0.0); it refuses an issue pod's locator, whose Sandbox
-- name carries no role (checkLocator in internal/runtime/sandbox/sandbox.go at that tag); and
-- nothing stops it booting on the newer schema, since Migrate applies the migrations it has not
-- recorded and compares nothing against the version the database is at, so it would boot and then
-- fail row by row.
--
-- Nothing of an issue's disk survives the rollback; push first. An issue's disk is its pod's own
-- and goes when the pod ends, a kept volume goes with its Sandbox, and the earlier release ends
-- every one of them: the dump was taken after the drain, so every claim in it is retired, and at
-- boot the earlier release sweeps orphans with a grace of 0 (reconcileBootOrphans in
-- internal/daemon/daemon.go at that tag), deleting every Sandbox labelled
-- legion.dev/project=<project> but the image probe's. That is every Sandbox this release made.
-- No step keeps a disk the earlier release can use: deleting a Sandbox with --cascade=orphan keeps
-- no ephemeral disk, since that disk belongs to the pod and not to the Sandbox, and the earlier
-- release never mounts a claim of this release's in any case. This release does the same if it
-- boots once on the restored database, which holds no issue record and only retired claims.
--
-- The steps, in this order, against the rollback runbook
-- docs/kubernetes/the-ways-back-a-rollback-runs.md: steps 1 and 2 below are its step 1 and its
-- step 2; steps 3 and 4 below run with every daemon stopped, in place of its steps 3 to 6, which a
-- restore replaces; step 5 below is its step 7.
--
-- 1. Have every running issue's work pushed, and confirm it, while this release still runs. List
--    the issue pods (kubectl -n <namespace> get pods -l
--    'legion.dev/project=<project>,legion.dev/issue' -L legion.dev/issue), then ask the role with
--    work in hand on each, through Dispatch, to push deliverable work to its assigned branch when
--    safe and permitted. For work saved on a recovery branch, confirm that the recorded full ref
--    in the recorded repository points to the recorded commit. Pushed work remains on its assigned
--    branch or recovery branch after rollback.
--
-- 2. Stop this release's daemon and keep it stopped:
--      kubectl -n <daemon namespace> scale deployment <daemon Deployment> --replicas=0
--      kubectl -n <daemon namespace> wait --for=delete pod -l <daemon pod labels> --timeout=5m
--    (legion stop for a daemon outside a Deployment). It stays at zero replicas until step 5
--    re-pins it: a crash restart, or a replica left running, after the restore boots this release
--    on the restored database, and that one boot sweeps every issue Sandbox with a grace of 0.
--    Stopping the daemon ends no pod: an issue pod keeps running, unsupervised, until the earlier
--    release's boot deletes its Sandbox in step 5. That window is the last in which anything on an
--    issue's disk can be read. For an issue whose push step 1 could not confirm, copy what the
--    workspace at /legion/workspaces/<owner>/<repo>/<issue key lowercased> holds that its branch
--    on GitHub does not out of its still-running pod with tar, rebuild it in a throwaway
--    container, and push the bundle from a clone of your own. Run no git, jj or omp in the pod and
--    bring no credential into it: a kubectl exec -c roles shell runs as user 1000, the launcher's
--    own user, so it can read every role's credentials, and git, jj and omp there obey the
--    configuration any role can write in the clone and workspace.
--
-- 3. Restore the dump into a new database the daemon's login owns, and point the earlier release's
--    postgres_dsn at it. Create the database as a login that may create one (an admin), owned by
--    the daemon's login, then restore as the daemon's login:
--      createdb <admin connection options> -O <daemon login> <new database>
--      pg_restore <daemon login's connection options> --exit-on-error --no-owner -d <new database> <dump file>
--    Both halves matter where the daemon's login is not a superuser. A database an admin owns
--    refuses the daemon's login a restore (pg_restore exits 1, permission denied for schema
--    public), and a restore an admin runs leaves every table the admin's, so the earlier release's
--    Migrate fails on its first read (permission denied for table schema_version) before it writes
--    anything. The admin must be a superuser or a member of the daemon's login: PostgreSQL 16
--    refuses createdb -O otherwise (must be able to SET ROLE "<daemon login>"), which is the case
--    for a managed instance's admin login. There, run GRANT <daemon login> TO <admin login>; first,
--    as a role that holds ADMIN OPTION on the daemon's login: the role that created it, or a
--    superuser. Any other role is refused (permission denied to grant role "<daemon login>"), even
--    an admin with CREATEROLE, where the daemon's login was created by another role. Every one of
--    these refusals comes before any write.
--    The database this release ran on is left untouched, and with it the shared session tables
--    under a login of their own. Restoring into that database does not work: pg_restore --clean
--    --if-exists exits 1 there, since this release's foreign keys onto claims and issues keep it
--    from dropping either table (cannot drop table public.claims because other objects depend on
--    it) and the restore then meets the tables still there (relation "claims" already exists),
--    leaving schema_version at 32 with this release's tables and claims in place. Run 2026-10-26
--    07:31Z on postgres:16.15 (Docker), at head 5511b8ad7, and again 2026-10-26 08:18Z with a
--    daemon login that is not a superuser: createdb -O and pg_restore as above exited 0, and the
--    daemon's login read schema_version 32 and its claim from the new database, while the
--    admin-owned database and the admin's restore failed as quoted. The GRANT was run the same day:
--    by an admin with CREATEROLE that is not a superuser, on a daemon login a superuser created, it
--    failed as quoted; by an admin that created the daemon login itself, it and the createdb -O
--    both exited 0.
--
-- 4. Put legion.yaml back, the copy of the whole file the upgrade said to keep, and run the
--    earlier release's legion start --check-config on it. The earlier release reads the file
--    before it opens the database or the cluster, and refuses this release's shape key by key, so
--    a daemon re-pinned on the file as this release left it never starts: the top-level keys this
--    release added, each unknown key <key> (classify in internal/config/config.go at that tag) —
--    capabilities, production_check_hours, pod_update_max_open_rounds, pod_update_rounds_per_minute,
--    worker_backends and role_config_files; under projects.<KEY>, the repo the earlier release
--    requires (projects.<KEY>.repo must be "owner/name" (got "undefined"), readProject in
--    internal/config/stage3.go) and every key this release added there, commit_issue_trailer_repos,
--    deploys, memory, merge and production_check, each Unknown key "projects.<KEY>.<key>";
--    tree_volume where this release's file sets issue_volume, one resources.<role> entry per
--    workflow role where it sets resources.issue, and resources.controller as that entry's requests
--    and limits where it sets cpu, memory, cpu_request and memory_request; every other key of the
--    runtime.kubernetes block this release added, each refused by name the same way —
--    session_database, plugins, repository_cache, setup, agent_secrets.token_file, a pod volume of
--    kind persistent_volume_claim or nfs, and a secret or config_map volume's default_mode; and a
--    database session store, so the file puts session_store back to pvc, or leaves it unset, and
--    removes session_dsn_secret with it (checkSessionStore in internal/config/kubernetes.go refuses
--    postgres, cloudsql-iam and the secret beside pvc). No data is lost to any of these refusals —
--    each comes before the daemon's first write and names its key — but the daemon stays down until
--    the file is back.
--
-- 5. Re-pin the earlier release and scale its Deployment back to one replica.
--
-- What the rollback loses, then: every issue's disk, with whatever of its workspace was not pushed
-- (step 1 and step 2's window are the only ways to keep it); the record of every tree this release
-- ran (the restored claims are the drained ones, so the earlier release resumes no role and knows
-- no issue of those trees); every session this release's agents had, which stay as rows in the
-- session tables of the database this release ran on, untouched, where the earlier release never
-- looks; and the controller's session. Dispatch keeps the statuses this release wrote, and each
-- issue's branch on GitHub keeps what was pushed. Hand each tree back to the earlier release as
-- new work, its root todo with the legion label, once its branch holds what you kept.
--
-- It carries no way back.
create table tree_lifecycles (
    project text not null,
    tree text not null,
    epoch bigint not null check (epoch > 0),
    authority text not null check (authority in ('workflow', 'operator')),
    cleanup_started boolean not null default false,
    cleanup_confirmed_at timestamptz,
    updated_at timestamptz not null default now(),
    primary key (project, tree)
);

alter table claims add column tree_epoch bigint not null default 0 check (tree_epoch >= 0);

-- Trees admitted before the barrier existed stay runnable at epoch one: workflow roots from their
-- issue rows, operator trees from the claims no workflow issue backs. Their claims bind it.
insert into tree_lifecycles (project, tree, epoch, authority)
select distinct regexp_replace(lower(i.project), '[^a-z0-9]', '', 'g'), i.key, 1, 'workflow'
from issues i
where i.key = i.tree
on conflict do nothing;

insert into tree_lifecycles (project, tree, epoch, authority)
select distinct c.project, c.tree, 1, 'operator'
from claims c
where c.tree <> '' and not exists (select 1 from issues i where i.key = c.tree)
on conflict do nothing;

update claims c set tree_epoch = 1
where exists (select 1 from tree_lifecycles l where l.project = c.project and l.tree = c.tree);
