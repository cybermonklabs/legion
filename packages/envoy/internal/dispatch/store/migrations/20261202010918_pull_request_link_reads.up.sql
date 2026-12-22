-- 20261202010918_pull_request_link_reads.up.sql
-- replaces: 20261202010918_pull_request_link_reads.up.sql sha256:6653173e572e53d00eec463b7673fb7d67faf6ecfce399c5475dea90eae247a1
--
-- The reads of pull requests that changes of issue links owe the merge window.
--
--   repo, number  the pull request: its repository's name, lowercased, and its number.
--   generation    the newest change's number, from pull_request_link_read_generations. Each change
--                 of an issue's links writes one through linkedReadsOwed, in the issue write's
--                 own transaction, when the pull request is open, or not yet seen, or closed
--                 without merging, in a repository the window runs for. An overtaken attribution uses
--                 linkedReadsOwed too; incompleteWindowAttribution and stampRefusedWindowHead
--                 write generations for incomplete or refused head reads.
--                 The window's read deletes the row only where it still holds the generation the
--                 read selected, so an older read never ends a newer change's read.
--   due_at        when a refresh may read the head: the change's time or a minute after a
--                 refused read. A complete pass can take a finite entry before it is due. It
--                 parks entries with no open or merged head at infinity, outside both
--                 selections. A head write that stores open or merged makes the entry due again.
--
-- While a row stands, the window takes the pull request's issue as not read
-- (delivery.WindowPullRequest.LinkReadOwed). A link is the first source of a pull request's issue,
-- and the head row stores neither the body nor the commit messages the attribution also reads, so
-- the link reaches the head row through that read. The row is written in the issue write's
-- transaction, so a process
-- that dies after the commit still leaves it, and the window's complete pass, at its start and
-- every five minutes under its lease, reads eligible entries with no notification. The issue
-- write looks up heads without locking them, and locks only its own owed rows, last in its
-- transaction.
--
-- A new table and sequence: nothing existing is read, locked or rewritten, and the release before
-- this one neither reads nor writes them, so it rolls beside this one
-- (`internal/dispatch/store/README.md`); a link a process of that
-- release writes owes the window nothing, and the delivery reconcile reads that pull request's
-- head row.
-- replaces: 20261202010918_pull_request_link_reads.up.sql sha256:e27bff2f1050546a243340f40be6e3dd6948ddb4c90ca60281f6fe724270508c
-- replaces: 20261202010918_pull_request_link_reads.up.sql sha256:abb7cad41ff8b0915500c1fa76886d6745f76d031349b97e29d0632e1741aec9
-- replaces: 20261202010918_pull_request_link_reads.up.sql sha256:4ff31d982b9b9fc71e75766486bca9b8093fa2515791ecbbf13a68be2ad0e941
-- replaces: 20261202010918_pull_request_link_reads.up.sql sha256:f7eca0bf353f83e1a653f6cc2d78228548f55b3ad726b26d6d1363cae68b54af
--
-- Until a later release removed it, the repository rename pass moved a pending read to the new
-- name and folded it into any entry already present, assigning a new generation for a collision
-- and retaining the earlier due time. After that removal, no statement moved an entry to another
-- name.
-- The index on `(repo, due_at)` serves the window's selection of due reads.
create sequence pull_request_link_read_generations;

create table pull_request_link_reads (
    repo text not null,
    number integer not null,
    generation bigint not null,
    due_at timestamptz not null,
    primary key (repo, number)
);

create index pull_request_link_reads_due on pull_request_link_reads (repo, due_at);
