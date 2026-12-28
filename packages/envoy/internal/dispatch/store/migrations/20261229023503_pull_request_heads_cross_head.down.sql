-- Run by hand outside a transaction, before rolling back 20261229023500.
drop index concurrently if exists pull_request_heads_cross_head;
