-- 20261130181734_artifact_reviews_carries_version_backfill.up.sql — the version each review
-- Dispatch carried before 20261130181700 follows, on the review's row.
--
-- Each review whose carries_version is null and whose answer by the rule is a version takes that
-- version: the rule of 20261130181700 (artifact_review_carried_version), the one the trigger
-- there gives a review the release before this one writes, so a carry reads the same whichever
-- side of the migration it was written on. Every other review keeps null, which is what it
-- carries. The update calls the rule only on an approval whose reason opens with a carry
-- sentence's first words, the only rows it can answer a version for. It writes carries_version
-- alone, a column no release before 20261130181700 reads, so it changes no value any reader had.
-- Its census answers 0, for the reason its census file gives.
--
-- It is one statement in a migration of its own, as 20261125144002 is split from 20261125143901,
-- so the ACCESS EXCLUSIVE lock that 20261130181700's ALTER takes does not stay held while this
-- reads the table: that lock committed with 20261130181700, so no reader of artifact_reviews
-- waits on it here. The update takes artifact_reviews' ROW EXCLUSIVE lock, which holds off no
-- read and no write of another row, and a lock on each row it writes until it commits. The census
-- taken before a deploy applies this migration refuses it if artifact_reviews'
-- pg_total_relation_size, its table, indexes and TOAST together, is above
-- pgmigrate.CensusTableLimit, 1 GiB, before anything is written.
--
-- It takes no `skip locked`, unlike 20261125144002: a row it skipped would read null for ever,
-- since no later write fills a stored row (this release names carries_version on its insert, and
-- the trigger runs only on an insert). Every row it can see was committed before 20261130181700,
-- whose ACCESS EXCLUSIVE lock waited out every transaction that had inserted a review, or was
-- inserted after it holding the rule's answer from the trigger or the value its insert named.
-- After its insert, a review's row is written by its own transaction's event_seq update
-- (docs.queueReview) and by 0120's deferred trigger, each only on a row its own uncommitted
-- transaction inserted, which this statement does not see, and by the boot fill of content
-- hashes (docs.FillReviewContentHashes), which a process runs after its migrations. A row lock it
-- does wait for is bounded by the runner's lock_timeout, and the migration is then tried again
-- (cmd/dispatch/README.md, "Database migrations"). It sets no column that the content-hash update
-- trigger watches (`before update of content_sha256, content_sha256_source`, 20261105084017), so
-- that trigger does not run.
update artifact_reviews
set carries_version = artifact_review_carried_version(id, artifact_id, state, actor, reason)
where carries_version is null
  and state = 'approved'
  and reason like 'Carried forward from the approval of version %'
  and artifact_review_carried_version(id, artifact_id, state, actor, reason) is not null;
