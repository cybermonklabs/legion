-- replaces: 0136_dashboard_assets.up.sql sha256:4a2f5cf7d0aa3c0d109a4f081acccdf758102fad4d4327b414bf164ec520ce95
--
-- INFRA-559: every server process keeps its build's dashboard assets in the database, so a page of
-- one build is served its chunks by a process running another. A rolling update and a rollback run
-- two builds behind one load balancer at once, and each image carries its own build's web dist
-- alone: a tab holding build A's page asks for A's content-hashed chunks, and whichever process
-- answers must have them. Each build's assets are published before any process of that build
-- serves (internal/dispatch/dashboard.Publish): by `envoy-dispatch migrate`, or, with
-- DISPATCH_MIGRATE_STEP off, by each process at boot, before it listens. Every process answers a
-- local miss under /assets/ from here (routes.AssetStore).
--
-- dashboard_builds is one row per published build: its build id (the hex of the first 16 bytes of
-- sha256 of its compiled index.html, routes.DashboardBuild), the entry chunk its page names
-- (`/assets/index-*.js`, which a tab compares to tell builds apart), a commit column that
-- dashboard.Publish leaves at its default '' (each process records its own commit in
-- server_processes), and when a process first and last started on it, on the database clock. A
-- publication sets both times when it inserts the row and renews last_started_at when the row is
-- there. The page's ETag hashes those index.html bytes only when the server inserts no RUM head
-- into the page: routes' servePage inserts that head before it hashes the page. The prune that
-- follows each publication keeps the builds a live process runs and the 20 started most recently
-- (dashboard.Prune), so last_started_at is what a restart renews.
--
-- At this release dashboard_assets held each file once by its path below the dist
-- (`assets/<relative path>`, the key the static handler asked for), with its size and sha256: Vite
-- wrote a changed file under a new name, so two builds that held one path held one file, and a
-- path's bytes were written once and never updated. A path stored with another hash was a
-- collision the publish logged and left.
--
-- dashboard_build_assets links each build to every file below its dist's assets and source-maps
-- directories (dashboard.Publish), not to its index.html. A build row is written in the
-- transaction that writes its links, so a build row present is a build complete, and a restart on
-- it writes no bytes. The cascade drops a pruned build's links; the prune then deletes every asset
-- no build links, and the asset's foreign key refuses to delete one a build still holds.
--
-- Three new tables: nothing existing is read, locked or rewritten, and the release before this
-- one never reads or writes them, so it serves beside this one unchanged while both run, and a
-- rollback is an image rollback alone
-- (`internal/dispatch/store/README.md`).
--
-- replaces: 0136_dashboard_assets.up.sql sha256:73b298f39e6b2c48a44f452158d436c9ade6fd94b0acf7becd52e4883b464df0
-- replaces: 0136_dashboard_assets.up.sql sha256:b834477c101bf3615d628e3b13ecc826aa6b8d1ae2987e08f5c0351773e84a21
-- replaces: 0136_dashboard_assets.up.sql sha256:7b35f616ece1d22a4e4189956693b9e9c72bd00bd1ce6ac8f8586bac05851c9a
-- replaces: 0136_dashboard_assets.up.sql sha256:952bfd84dfa1052058c777e7926611ed33bf974f623f4a9ebe92aa1fd1e8380f
-- The preceding release still served its own pages from its image. An image
-- rollback leaves these tables in place for the next release that uses them; that release's
-- dashboard pass, run by its `envoy-dispatch migrate` or, with DISPATCH_MIGRATE_STEP off, by each
-- boot, prunes unused assets subject to `dashboard.Prune`'s build retention rule.
create table dashboard_builds (
    build text primary key,
    entry text not null,
    commit text not null default '',
    first_started_at timestamptz not null default now(),
    last_started_at timestamptz not null default now()
);

create table dashboard_assets (
    path text primary key,
    content bytea not null,
    size integer not null,
    sha256 bytea not null,
    created_at timestamptz not null default now()
);

create table dashboard_build_assets (
    build text not null references dashboard_builds on delete cascade,
    path text not null references dashboard_assets,
    primary key (build, path)
);

-- The prune's sweep of unlinked assets finds a path's links by path; the primary key leads with
-- the build.
create index dashboard_build_assets_path on dashboard_build_assets (path);
