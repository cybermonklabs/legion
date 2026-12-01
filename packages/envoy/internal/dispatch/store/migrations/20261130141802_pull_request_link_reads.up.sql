-- 20261130141802_pull_request_link_reads.up.sql
--
-- The reads of pull requests that changes of issue links owe the merge window.
--
--   repo, number  the pull request: its repository's canonical name, lowercased, and its number.
--   generation    the newest change's number, from pull_request_link_read_generations. Each change
--                 of an issue's links to the pull request's URL writes a new one, in the issue
--                 write's own transaction (delivery.Attributor.QueueLinkedReads), while the pull
--                 request is open in a repository the window runs for; so does a read whose
--                 attribution such a change overtook (delivery.Attributor.RefreshPullRequestHead).
--                 Only the window's read deletes the row (delivery.WindowReconcile.readLinkedHeads),
--                 and only where it still holds the generation that read selected, so an older read
--                 never ends a newer change's read.
--   due_at        when a refresh may make the read: the change's time, or a minute after a read
--                 GitHub refused. A complete pass of the window makes it whatever its time.
--
-- While a row stands, the window takes the pull request's issue as not read
-- (delivery.WindowPullRequest.LinkReadOwed). A link is the first source of a pull request's issue,
-- and the head row stores none of the other facts the attribution reads, so the link reaches the
-- head row through that read. The row is written in the issue write's transaction, so a process
-- that dies after the commit still leaves it, and the window's complete pass, at its start and
-- every five minutes under its lease, reads it with no notification. The write takes no lock on
-- a head row or an owner: it reads which pull requests are open without locking them, and locks
-- only its own rows, last in its transaction.
--
-- A new table and sequence: nothing existing is read, locked or rewritten, and the release before
-- this one neither reads nor writes them, so it rolls beside this one (cmd/dispatch/README.md,
-- "Database migrations"); a link a process of that release writes owes the window nothing, and
-- the delivery reconcile reads that pull request's head row. The census answers 0.
create sequence pull_request_link_read_generations;

create table pull_request_link_reads (
    repo text not null,
    number integer not null,
    generation bigint not null,
    due_at timestamptz not null,
    primary key (repo, number)
);

create index pull_request_link_reads_due on pull_request_link_reads (repo, due_at);
