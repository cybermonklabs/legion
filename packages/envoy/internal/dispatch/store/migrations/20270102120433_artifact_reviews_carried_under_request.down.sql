-- 20270102120433_artifact_reviews_carried_under_request.down.sql: run it without --single-transaction.
-- Without this index the approvals carried under a request are found by a read of every row of
-- artifact_reviews, and are the same.
drop index concurrently if exists artifact_reviews_carried_under_request;
