-- Run by hand outside a transaction, before rolling back past 20261206171411. Nothing of the release
-- before reads the index. Without it, an insert or a delete of a project reads going_requests whole to find the requests whose copied project it sets.
drop index concurrently if exists going_requests_project;
