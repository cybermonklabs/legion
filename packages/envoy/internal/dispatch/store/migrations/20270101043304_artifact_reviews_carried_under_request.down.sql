-- Run by hand outside a transaction. Without this index the approvals carried under a request are found
-- by a read of every row of artifact_reviews, and are the same. The version stays recorded, so no boot
-- builds it again.
drop index concurrently if exists artifact_reviews_carried_under_request;
