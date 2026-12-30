-- Run by hand outside a transaction, before 20261229080704 goes down: this index uses its function. An image rollback can leave
-- the index in place, since it changes no answer. Its migration version stays recorded, so a boot does not build it again.
drop index concurrently if exists public.delivery_pull_requests_search_keys;
