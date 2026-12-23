-- 20261222175000_release_pass_receipts.up.sql
--
-- One receipt per build and pass records that the pass completed for that build. Nothing prunes
-- these rows. This is an expand migration: no older build reads or writes the table, and creating
-- it neither locks nor rewrites an existing table. An older build can still serve during a roll or
-- after an image rollback (internal/dispatch/store/README.md, "Rolling releases"). A database that
-- ran this migration under an earlier version, 20261203123505, 20261222062500 or 20261222154957,
-- holds the table already.
-- replaces: 20261222175000_release_pass_receipts.up.sql sha256:65c9fb981df0d3f3e51c5aa97975a221750c29613e5691078256122f7184ef53
create table if not exists release_pass_receipts (
    pass text not null,
    build text not null,
    completed_at timestamptz not null default now(),
    primary key (pass, build)
);
