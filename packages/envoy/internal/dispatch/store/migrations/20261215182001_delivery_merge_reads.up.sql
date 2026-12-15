-- 20261215182001_delivery_merge_reads.up.sql
--
-- The order of the reads of merged pull requests the delivery timeline makes. The GitHub intake's
-- read of a merge, the delivery reconcile's repair of an owed one, its completion of a partial row,
-- its merged-PR search and its attribution backfill can read one pull request at once, and the
-- answer of the read that began first can land last. So each read takes a ticket of
-- delivery_merge_read_tickets before it asks GitHub (delivery.takeMergeRead), and writes or deletes
-- the pull request's delivery_pull_requests row only where no read with a later ticket has written
-- it, recording its own ticket here in the same transaction (delivery.mergeRead.claim). The
-- attribution backfill reads only the pull request's attribution inputs, so it orders those alone
-- (delivery.mergeRead.claimInputs): a whole read that began before it still writes every other
-- fact, and keeps the inputs the backfill stored. The row is kept apart from delivery_pull_requests
-- because a read deletes that row for a pull request outside the population, and the order must
-- outlive it.
--
--   delivery_merge_read_tickets a sequence no table owns, so no reset of a table restarts it and a
--                               read still running never meets its own ticket again.
--   delivery_merge_reads        one row per (repo, number): the pull request, with the repository
--                               named as the envelope names it; written, the ticket of the whole
--                               read whose answer the delivery row holds, 0 where none has written
--                               it; and inputs_written, the ticket of the backfill read whose
--                               attribution inputs it holds, 0 where none has.
--
-- Both are new and hold nothing. The release before this one neither reads nor writes them, so
-- while both run, its reads write a pull request's row whichever began last, as they did before.
-- The census answers 0.
--
-- The way back is an image rollback alone. By hand, with no process of this release serving:
--
-- drop table delivery_merge_reads;
-- drop sequence delivery_merge_read_tickets;
-- delete from schema_migrations where version = 20261215182001;
create sequence delivery_merge_read_tickets;

create table delivery_merge_reads (
    repo text not null,
    number bigint not null,
    written bigint not null default 0,
    inputs_written bigint not null default 0,
    primary key (repo, number)
);
