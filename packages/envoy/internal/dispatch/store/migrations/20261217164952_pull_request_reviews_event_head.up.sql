-- 20261217164952_pull_request_reviews_event_head.up.sql
--
-- Where a review row of the merge window (pull_request_reviews) got its commit, its reviewer's
-- account type, and whether a writers-only read has answered it:
--   reviewer_type      GitHub's account type of the reviewer: User for a person, Bot for an App
--                      (the review event's review.user.type, or GraphQL's __typename of the
--                      review's author in a listing); null where neither said.
--   head_from_event    true where an authenticated review event wrote the row, so commit_sha is
--                      the commit that event carried. GitHub's listing moves a review's commit to
--                      the pull request's current head, so a row a listing alone wrote holds no
--                      head an approval can be judged at. The window reconcile never deletes such
--                      a row and changes only its write_access, write_access_read and a
--                      dismissal (delivery.WindowReconcile.writePull).
--   write_access_read  true where a writers-only read of GitHub answered the row: write_access is
--                      then that read's answer, true where it listed the reviewer and false where
--                      it left them out. An opinion an event writes starts unread. A row whose
--                      write_access is true was answered by such a read whatever this column holds,
--                      as every row an earlier release wrote with it, so the window reads an
--                      approval as unconfirmed only where both are false (delivery.unconfirmedReview).
--
-- Three columns with constant defaults: a catalog change that rewrites no row. Each existing row
-- reads as one no event wrote, and its write_access says whether a writers-only read answered it,
-- as before. The release before this one writes none of the three, so a row it inserts reads as a
-- listing's (head_from_event false) or as an unread event's (write_access false), which is what it
-- meant there. While it serves beside this one it still deletes the rows a listing does not hold,
-- an event's among them: that loses the event's head for good, which only takes an approval away.
-- An image rollback leaves these additive columns and the trigger in place; no down migration is
-- needed.
alter table pull_request_reviews
    add column reviewer_type text,
    add column head_from_event boolean not null default false,
    add column write_access_read boolean not null default false;

-- An update of an event's row that moves its commit or its review, written by a writer that does
-- not say it keeps the event's provenance, takes that provenance away: the release before writes
-- a listing's commit over a row (its listing write of the same review, and its write of a later
-- listed opinion over a dismissed row it keeps) and leaves head_from_event as it was, which would
-- show a listing's head as an event's. This release's writer of opinions says so for its own
-- transaction (delivery.writeWindowReview sets dispatch.review_provenance to 'kept'), and each of its
-- writes sets head_from_event itself. A row losing its provenance supplies no approval.
create function pull_request_reviews_event_head() returns trigger language plpgsql as $$
begin
    if old.head_from_event and new.head_from_event
        and (new.commit_sha <> old.commit_sha or new.review_id <> old.review_id)
        and coalesce(current_setting('dispatch.review_provenance', true), '') <> 'kept' then
        new.head_from_event := false;
    end if;
    return new;
end;
$$;

create trigger pull_request_reviews_event_head before update on pull_request_reviews
    for each row execute function pull_request_reviews_event_head();
