-- Run by hand outside a transaction. It serves only a rollback of Dispatch below its rollback floor, to a
-- build that needs the narrow index: build that index first.
drop index concurrently if exists user_threads_dismissed_covering;
