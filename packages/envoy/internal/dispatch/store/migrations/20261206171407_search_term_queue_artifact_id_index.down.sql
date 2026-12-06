-- Run by hand outside a transaction, before rolling back past 20261206171407. Nothing of the release
-- before reads the index. Without it, a change of a document reads search_term_queue whole to find the rows whose copied project it sets.
drop index concurrently if exists search_term_queue_artifact_id;
