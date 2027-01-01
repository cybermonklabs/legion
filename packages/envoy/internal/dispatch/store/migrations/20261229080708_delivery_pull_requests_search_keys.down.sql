-- Run by hand outside a transaction, before 20261229080131 goes down: this index uses its function. An image rollback can leave
-- the index in place, since it changes no answer. A server whose release declares the index builds it again.
drop index concurrently if exists public.delivery_pull_requests_search_keys;
