-- Run by hand outside a transaction, before rolling back 20270101094306.
drop index concurrently if exists pull_request_heads_cross_head;
