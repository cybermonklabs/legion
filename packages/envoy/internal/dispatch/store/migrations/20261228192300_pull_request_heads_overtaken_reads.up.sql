-- Lets the end of a read of GitHub see that something asked for another read while it ran.
--
--   unread_marks               the number of the newest mark that left the row unread, 0 where none
--                              did. Every mark sets it, on a row that is unread already too
--                              (delivery.LeaveLinkedHeadsUnread, delivery.LeaveClosedHeadsUnread).
--   pull_request_unread_marks  the sequence those numbers come from. A read takes its newest number
--                              before it asks GitHub, and neither the read's write of a row nor its
--                              stamp makes a row read that holds a higher one
--                              (delivery.UpsertPullRequestHead, delivery.MarkPullRequestHeadChecked).
--   ci_read_whole_asks         how many whole CI reads were asked for on the row
--                              (delivery.RequestCIWholeReads). A read takes the count with the row
--                              before it reads, and its end clears the request
--                              (delivery.ClearCIWholeRead) only where the count is still that one.
--
-- All rows share the one sequence. A read of a commit's pull requests learns their rows from GitHub's
-- answer alone, so it has no row's number to take before it asks. One pull request can also have a row
-- under a second spelling of its repository, and a row can move to another key or be deleted and
-- stored again, so a count that each row kept for itself would not compare. A whole CI read always
-- starts from its row, so its count is the row's own.
--
-- Each column's default is a constant, so the add rewrites no stored row and holds ACCESS EXCLUSIVE on
-- pull_request_heads for the catalog write alone. No trigger reads either column, so a mark or a
-- request alone owes no issue a settle. The release before this one names neither the columns nor the
-- sequence and serves beside this one: a mark that it makes, or a request that it repeats for one
-- commit, can still be lost to a read that began before. An image rollback leaves all three in place,
-- so no down migration is needed.
alter table pull_request_heads
  add column unread_marks bigint not null default 0,
  add column ci_read_whole_asks bigint not null default 0;

create sequence pull_request_unread_marks owned by pull_request_heads.unread_marks;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (unread_marks, ci_read_whole_asks) on public.pull_request_heads to dispatch_reader;
  end if;
end
$$;
