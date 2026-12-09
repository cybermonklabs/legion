-- The migration creates an empty ledger and one function and replaces two trigger functions.
-- Its SHARE locks on artifact_versions, check_results and handoffs wait for old-body writers, but
-- it reads and rewrites no row. The ledger does not exist at this schema, so the census must not
-- read it.
select 0;
