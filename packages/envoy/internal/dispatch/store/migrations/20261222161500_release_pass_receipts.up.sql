-- 20261222161500_release_pass_receipts.up.sql
--
-- One receipt per build and pass records that the pass completed for that build. Nothing prunes
-- these rows. This is an expand migration: no older build reads or writes the table, and creating
-- it neither locks nor rewrites an existing table. An older build can still serve during a roll or
-- after an image rollback (cmd/dispatch/README.md, "Database migrations"). A database that ran this
-- migration under an earlier version, 20261203123505, 20261222062500 or 20261222154957, holds the
-- table already.
create table if not exists release_pass_receipts (
    pass text not null,
    build text not null,
    completed_at timestamptz not null default now(),
    primary key (pass, build)
);
