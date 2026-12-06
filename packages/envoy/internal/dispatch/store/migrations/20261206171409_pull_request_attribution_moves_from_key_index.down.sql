-- Run by hand outside a transaction, before rolling back past 20261206171409. Nothing of the release
-- before reads the index. Without it, a change of an issue reads pull_request_attribution_moves whole to find the moves whose copied project it sets.
drop index concurrently if exists pull_request_attribution_moves_from_key;
