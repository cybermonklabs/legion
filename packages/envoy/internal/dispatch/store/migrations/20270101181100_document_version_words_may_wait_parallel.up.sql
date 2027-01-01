-- Let a statement that asks document_version_words_may_wait have a parallel plan.
--
-- The function only reads document versions, so a parallel worker may run it. PostgreSQL takes a function without this
-- label for one that no worker may run, and then plans the whole statement without workers.
--
-- document_version_words keeps the default. It calls search_vector, which catches an error, and a worker cannot start the
-- subtransaction that this takes.
--
-- Only the label changes, so this file locks no table and the release before reads and writes as it did.
alter function public.document_version_words_may_wait() parallel safe;
