-- The migration creates an empty ledger and two functions and replaces two trigger functions.
-- Its SHARE lock on embeddings waits for old-body writers, but it reads and rewrites no row.
-- The ledger does not exist at this schema, so the census must not read it.
select 0;
