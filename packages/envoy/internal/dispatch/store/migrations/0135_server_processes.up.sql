-- replaces: 0135_server_processes.up.sql sha256:0b05c1e0961b4a5cf23801609159d60f87ae652f8c0f8390d054b48800a434d9
-- replaces: 0135_server_processes.up.sql sha256:9f766b151fc0f89639ef89dbfbcb196d121033c03f85be616b57352d481384a7
-- replaces: 0135_server_processes.up.sql sha256:89cfd2e6fb33058965bc86541d10c893db99bb00f6aa39c2c4aed50a07be909e
-- replaces: 0135_server_processes.up.sql sha256:61c5bf26ef165c5dbe8cc9d0eb556045e65aab134a66aff0c41f2e171d27b342
-- replaces: 0135_server_processes.up.sql sha256:675692ac12ac9fef674b5462146a5cf5c8ca829e7cfa6e5830cbc8b93529aaac
create table server_processes (
    instance uuid primary key,
    commit text not null default '',
    dashboard_build text not null default '',
    signing_keys text[] not null default '{}',
    started_at timestamptz not null default now(),
    heartbeat_at timestamptz not null default now()
);

create table server_build_announcements (
    seq bigint generated always as identity primary key,
    commit text not null,
    announced_at timestamptz not null default now(),
    published_at timestamptz
);
