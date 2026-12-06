-- Run by hand outside a transaction, before rolling back past 20261206171406. Nothing of the release
-- before reads the index. Without it, a change of an issue reads search_term_queue whole to find the rows whose copied project it sets.
drop index concurrently if exists search_term_queue_issue_key;
