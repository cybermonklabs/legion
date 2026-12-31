-- replaces: 20261222175000_release_pass_receipts.up.sql sha256:65c9fb981df0d3f3e51c5aa97975a221750c29613e5691078256122f7184ef53
create table if not exists release_pass_receipts (
    pass text not null,
    build text not null,
    completed_at timestamptz not null default now(),
    primary key (pass, build)
);
