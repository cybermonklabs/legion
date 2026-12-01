-- 20261130181734_artifact_reviews_carries_version_backfill.up.sql — the version of the approval
-- each review Dispatch carried before 20261130181700 stands for, on the review's row.
--
-- Each review that is a carry by the rule of 20261130181700 (artifact_review_carried_approval,
-- the one the trigger there reads for a review the release before this one writes) takes the
-- version the person approved, so a carry reads the same whichever side of the migration it was
-- written on. Every other review keeps null, which is what it carries. The statement reads the
-- rule only for an approval whose reason opens with a carry sentence's first words, the only rows
-- it can find a carry for. It writes carries_version alone, a column no release before
-- 20261130181700 reads, so it changes no value any reader had. Its census answers 0, for the
-- reason its census file gives.
--
-- A carry stands for the approval its reason names, at version N, and where that approval is
-- itself a carry, for the approval that one stands for: the earlier releases name in a carry's
-- reason the version of the review it carried, so a carry of a carry names a carry. Each such
-- approval is a row this statement fills too, and one statement does not read its own writes, so
-- it walks each chain itself rather than reading the rule's answer (artifact_review_carried_version)
-- of each row: `named` is each carry with the approval it names, and `filled` starts from each
-- carry whose named approval is no carry of `named`, which stands for that approval's own
-- carries_version where it records one, else for N, and goes on to each carry that names a
-- carry it filled, which stands for the same version. A carry no chain reaches from such a start,
-- one of a cycle of reasons that name each other, which no carry of Dispatch writes, is left as it
-- is. Each review is filled once: it names one approval, so it is reached from one start alone.
--
-- A carry the release before wrote between the two migrations already holds the trigger's
-- answer, and that answer read the approval it names before this statement filled it, so a carry
-- of a carry from those moments names N where the person approved an earlier version. The
-- statement reads those rows again with the rest: every row it can see was committed before
-- 20261130181700, whose ACCESS EXCLUSIVE lock waited out every transaction that had inserted a
-- review, or was inserted after it by the release before, holding the trigger's answer, since this
-- release serves only once its migrations have run. It writes a row only where its answer is
-- another value than the row holds.
--
-- It is one statement in a migration of its own, as 20261125144002 is split from 20261125143901,
-- so the ACCESS EXCLUSIVE lock that 20261130181700's ALTER takes does not stay held while this
-- reads the table: that lock committed with 20261130181700, so no reader of artifact_reviews
-- waits on it here. It is no DO block, which would take the table-size exemption and the
-- bounded-write admission from every later migration pending in the same deploy (pgmigrate's
-- takesLaterExemptions). The update takes artifact_reviews' ROW EXCLUSIVE lock, which holds off no
-- read and no write of another row, and a lock on each row it writes until it commits. The census
-- taken before a deploy applies this migration refuses it if artifact_reviews'
-- pg_total_relation_size, its table, indexes and TOAST together, is above
-- pgmigrate.CensusTableLimit, 1 GiB, before anything is written.
--
-- It takes no `skip locked`, unlike 20261125144002: a row it skipped would hold its value for
-- ever, since no later write fills a stored row (this release names carries_version on its
-- insert, and the trigger runs only on an insert). After its insert, a review's row is written by
-- its own transaction's event_seq update (docs.queueReview) and by 0120's deferred trigger, each
-- only on a row its own uncommitted transaction inserted, which this statement does not see, and
-- by the boot fill of content hashes (docs.FillReviewContentHashes), which a process runs after
-- its migrations. A row lock it does wait for is bounded by the runner's lock_timeout, and the
-- migration is then tried again (cmd/dispatch/README.md, "Database migrations"). It sets no column
-- that the content-hash update trigger watches (`before update of content_sha256,
-- content_sha256_source`, 20261105084017), so that trigger does not run.
with recursive named as (
  select review.id, carried.id as carried_id, coalesce(carried.carries_version, carried.version) as carries_version
  from artifact_reviews review
  join artifact_reviews carried
    on carried.id = artifact_review_carried_approval(review.id, review.artifact_id, review.state, review.actor, review.reason)
  where review.state = 'approved'
    and review.reason like 'Carried forward from the approval of version %'
), filled (id, carries_version) as (
  select named.id, named.carries_version
  from named
  where not exists (select 1 from named carry where carry.id = named.carried_id)
  union all
  select named.id, filled.carries_version
  from named
  join filled on filled.id = named.carried_id
)
update artifact_reviews
set carries_version = filled.carries_version
from filled
where artifact_reviews.id = filled.id
  and artifact_reviews.carries_version is distinct from filled.carries_version;
