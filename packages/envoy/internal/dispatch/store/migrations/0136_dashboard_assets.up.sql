-- replaces: 0136_dashboard_assets.up.sql sha256:4a2f5cf7d0aa3c0d109a4f081acccdf758102fad4d4327b414bf164ec520ce95
-- replaces: 0136_dashboard_assets.up.sql sha256:73b298f39e6b2c48a44f452158d436c9ade6fd94b0acf7becd52e4883b464df0
-- replaces: 0136_dashboard_assets.up.sql sha256:b834477c101bf3615d628e3b13ecc826aa6b8d1ae2987e08f5c0351773e84a21
-- replaces: 0136_dashboard_assets.up.sql sha256:7b35f616ece1d22a4e4189956693b9e9c72bd00bd1ce6ac8f8586bac05851c9a
-- replaces: 0136_dashboard_assets.up.sql sha256:952bfd84dfa1052058c777e7926611ed33bf974f623f4a9ebe92aa1fd1e8380f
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
