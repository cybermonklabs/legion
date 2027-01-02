-- artifact_reviews.spec_digest is the spec digest of the review's issue that the reviewer read, as
-- the issue's node held it (specquery.DigestSQL), where the review is an approval of the issue's
-- spec document that named one. An approval whose digest is no longer the issue's reads as changed
-- since (core.SpecChangedSince). A review with none, among them every review written before this
-- column, reads as changed since once the issue holds a settled criterion.
alter table artifact_reviews add column spec_digest text;
