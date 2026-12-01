-- 20261130181700_artifact_reviews_carries_version.up.sql — the version of the approval that a
-- review Dispatch carried stands for, on the review's row.
--
-- Dispatch carries a person's approval to a later version in the person's name
-- (docs.writeCarriedReview), and until now the carry's only mark was its reason, a sentence of
-- docs/approval_carry.go, so no reader could tell Dispatch's carry from the person's own
-- approval. carries_version is the version the person approved, however many carries stand
-- between, and null on every review that is no carry. Every row written before this migration
-- reads null, and 20261130181734_artifact_reviews_carries_version_backfill fills the carries
-- among them by the rule below.
--
-- The column is nullable and added with no default and no check, so the ALTER writes only the
-- catalog: it reads no row and rewrites none, and holds artifact_reviews' ACCESS EXCLUSIVE lock
-- for the catalog write alone; the runner's lock_timeout (pgmigrate.LockTimeout, 5 s) bounds the
-- wait for the lock. The default 0 is a second statement: set once the column exists, it changes
-- only what a later insert that leaves the column out writes, so every earlier row still reads
-- null.
--
-- The default is how a row that the release before this one writes is filled: that release
-- serves beside this one while the release rolls, and again for as long as a rollback lasts, and
-- its one insert of a review (docs.queueReview) names no carries_version. This release's insert
-- names the column every time, null where the review is no carry. A trigger keyed on a null, as
-- 0120's is on event_seq, cannot tell the two apart: 0120's works because this release writes
-- event_seq itself and no earlier release ever does, while here the release before's row and this
-- release's deliberate null would both be null, and such a trigger would mark as a carry a
-- person's own approval whose reason is a carry sentence word for word, though no reason's words
-- may set carries_version. 0 is no version, so only an insert that names no carries_version
-- gets it, which is the release before's; the trigger below runs on that value alone and
-- replaces it with the rule's answer, a version or null. The check keeps 0, and every other value
-- below 1, out of every stored row. It is added `not valid`, so it reads no stored row, and it
-- still refuses every row written or updated after it; no release validates it, since every row
-- below it is null.
--
-- The rule, which the trigger and the back-fill read: a review is a carry when it is itself an
-- approval, its reason is one of the sentences below, which the releases before this one write
-- when they carry an approval, naming a version N, and the same document holds another approval,
-- at version N, whose actor has the same kind and the same id (artifact_review_carried_approval).
-- Such a review carries that approval's own carries_version where that approval records one,
-- and N otherwise (artifact_review_carried_version), so that every stored carries_version is the
-- version the person approved: the earlier releases name in a carry's reason the version of the
-- review it carried, which can itself be a carry, and the later ones the version the person
-- approved. Every other review carries null. The sentences, each opening "Carried forward from the
-- approval of version N: " and ending with its full stop:
--   - whole, the three the earlier releases write: "the answer to a decision block was the whole
--     change since it", "this version's text is that version's, unchanged" and "this version's
--     text is that version's, with the questions it showed resolved open again";
--   - whole, the restore of a version an approval was carried to: "this version's text is version
--     M's, unchanged, which that approval was carried to", N being the version of the approval,
--     the one the rule matches, and M the version whose text the review's version holds;
--   - by its parts, the carry of the carry cases: the changes of the cases that carried, joined,
--     as any text that is not empty, and then ", were the whole change since it" at the very end.
--     Its middle is not spelled out, since a release that adds a case changes it.
-- More about the rule:
--   - An approval alone: a carry writes state 'approved' (docs.writeCarriedReview), so a request
--     for changes whose reason a person wrote as a carry sentence is no carry.
--   - The whole reason: Dispatch writes nothing before or after the sentence, and a reason that
--     only opens with its words is a person's. The sentences are written here as the releases
--     before write them; a release that changes their words names carries_version on its own
--     inserts, which this trigger does not touch.
--   - 1 to 9 digits with no leading zero, for N and for M: every such number is below integer's
--     largest, 2^31 - 1, so its cast never fails the insert or the back-fill, and a reason naming
--     a longer number carries nothing.
--   - The kind and the id, compared exactly, read as every other statement here reads an actor
--     (actor->>'kind', actor->>'id'): a carry copies the carried review's actor whole
--     (writeCarriedReview passes review.Actor), so every real carry matches, and no looser match
--     is needed.
--   - Another approval: the review is not the approval it carries. The trigger runs before its
--     row is stored and cannot meet it, and the back-fill leaves the row itself out by its id, so
--     both answer alike for every row.
--   - Where the same actor approved version N more than once, an approval that records no carry
--     answers first, so a person's own approval of N gives N.
-- The functions read the reviews of the review's own document alone, by artifact_id, which the
-- indexes of 0014 and 0120 key first, and the approval they found, by its id.
--
-- Every statement here is one the census admits as catalog-only (cmd/dispatch/README.md,
-- "Pre-deploy census": an alter table of add column with no default, set default and a not valid
-- check; a create function in sql and in plpgsql; a create trigger), so the migration is exempt
-- from the census's table size limit, and it holds the table's lock for catalog writes alone. A
-- trigger runs only on later writes, never on the rows already there. The migration is additive,
-- so rolling Dispatch back past it is an image rollback alone: the release before inserts over
-- this schema unchanged, and the trigger fills every review it writes. The identifier is the UTC
-- moment this was written, as `migrationid` requires of every migration past the numbered series.
alter table artifact_reviews add column carries_version integer;
alter table artifact_reviews alter column carries_version set default 0;
alter table artifact_reviews add constraint artifact_reviews_carries_version_check
  check (carries_version is null or carries_version >= 1) not valid;

-- The literal dot that ends each sentence is written `[.]`, not with a backslash, so the pattern
-- reads the same whatever standard_conforming_strings a session that calls the function has.
create function artifact_review_carried_approval(
  review_id uuid, review_artifact_id uuid, review_state text, review_actor jsonb, review_reason text
) returns uuid language sql stable as $$
  select carried.id
  from artifact_reviews carried
  where review_state = 'approved'
    and carried.artifact_id = review_artifact_id
    and carried.version = (regexp_match(review_reason,
      '^Carried forward from the approval of version ([1-9][0-9]{0,8}): (?:the answer to a decision block was the whole change since it|this version''s text is that version''s, unchanged|this version''s text is that version''s, with the questions it showed resolved open again|this version''s text is version [1-9][0-9]{0,8}''s, unchanged, which that approval was carried to|.+, were the whole change since it)[.]$'))[1]::integer
    and carried.state = 'approved'
    and carried.actor->>'kind' = review_actor->>'kind'
    and carried.actor->>'id' = review_actor->>'id'
    and carried.id <> review_id
  order by carried.carries_version nulls first
  limit 1
$$;

create function artifact_review_carried_version(
  review_id uuid, review_artifact_id uuid, review_state text, review_actor jsonb, review_reason text
) returns integer language sql stable as $$
  select coalesce(carried.carries_version, carried.version)
  from artifact_reviews carried
  where carried.id = artifact_review_carried_approval(review_id, review_artifact_id, review_state, review_actor, review_reason)
$$;

create function artifact_reviews_carries_version() returns trigger language plpgsql as $$
begin
  new.carries_version := artifact_review_carried_version(new.id, new.artifact_id, new.state, new.actor, new.reason);
  return new;
end $$;

create trigger artifact_reviews_carries_version before insert on artifact_reviews
  for each row when (new.carries_version = 0)
  execute function artifact_reviews_carries_version();
