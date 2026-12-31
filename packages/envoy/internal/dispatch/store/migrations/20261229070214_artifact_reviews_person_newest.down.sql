-- Run by hand outside a transaction. Without this index a person's reviews read every row of
-- artifact_reviews and answer the same. The version stays recorded, so no boot builds it again.
drop index concurrently if exists artifact_reviews_person_newest;
