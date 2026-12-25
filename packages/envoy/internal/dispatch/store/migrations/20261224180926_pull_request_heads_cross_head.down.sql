-- Run by hand outside a transaction, before rolling back 20261224180745.
drop index concurrently if exists pull_request_heads_cross_head;
