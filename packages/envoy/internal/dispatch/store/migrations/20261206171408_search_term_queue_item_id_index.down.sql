-- Run by hand outside a transaction, before rolling back past 20261206171408. Nothing of the release
-- before reads the index. Without it, a change of a message reads search_term_queue whole to find the rows whose copied project it sets.
drop index concurrently if exists search_term_queue_item_id;
