-- artifact_reviews.query_revision: the revision of the issue's spec query whose stored snapshot
-- (spec_query_snapshots) a person's review of the issue's spec binds. The review takes it from the
-- approval request's entry (model.AskApprovalDocument.QueryRevision), or, with no request open,
-- from the head of the issue's spec query when the review is written. The approval read says the
-- approval stands while that snapshot's digest is the head's digest, whatever the document's
-- version. Null for every review of a document that is not the spec of an issue with requirement
-- or check nodes, and for every review written before this migration; a null review is read by
-- its version, as before.
--
-- A nullable column with no default adds no rewrite and takes ACCESS EXCLUSIVE only for the
-- catalog change. The release before neither reads nor writes it, so it rolls beside this one
-- (internal/dispatch/store/README.md, "Rolling releases"): a review that release writes during
-- the roll holds null and is read by its version.
alter table artifact_reviews add column query_revision bigint;

do $$
begin
    if exists (select 1 from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (query_revision) on public.artifact_reviews to dispatch_reader;
    end if;
end
$$;
