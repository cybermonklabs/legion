-- 20261217063946_merge_bot_marks.up.sql
--
-- The merge bot's per-repository marks, one row for each repository and kind, in place of the four
-- tables of one row a repository that held them: merge_bot_judgements, merge_bot_outcome_claims,
-- merge_bot_staging_claims and merge_bot_tree_claims.
--   repo                  the repository, as DISPATCH_MERGE_WINDOW_REPOS names it.
--   kind                  judgement, the last window judgement the bot accepted (number), which
--                         mergebotstore.Store.RecordGroup locks while it decides; outcome_claim,
--                         staging_claim and tree_claim, the database-clock rate claims that pace
--                         the outcome, staging and tree steps across pods (claimed_at).
--   number                a judgement's number; null for every other kind.
--   claimed_at            a claim's time; null for a judgement.
--   half_cursor_at, half_cursor_id, half_cursor_ordinal
--                         a staging claim's place in the bounded walk of pending split halves
--                         (mergebotstore.Store.NextHalf); null for every other kind.
-- A kind is a row of its own, not a column of one row a repository, because RecordGroup holds its
-- judgement row `for update` while it reads the groups and inserts one, and a claim's renewal must
-- not wait for that.
--
-- The rows the four tables hold are copied here. This release still writes each of them beside
-- its row here, in the same statement, so the release before, which reads them, reads current
-- rows while this one rolls; the release after this one stops, and a later one drops them. A claim
-- the release before writes to one of them while this release rolls is not copied: a claim only
-- paces a step. A judgement is allocated under the window's lease but recorded in the bot's own
-- loop, which a bot of each release keeps running for an hour after its last pass, so the release
-- before can accept one there while this release rolls. It is not copied either, but this
-- release's RecordGroup and LatestJudgement take the greater of it and the mark, so no judgement is
-- lowered. The four tables hold a row only for a repository whose bot mode is not off, and every
-- production repository's mode is off.
--
-- A new table, and reads of four tables of a row a repository; the release before neither reads
-- nor writes this one. Rollback is an image rollback.
create table merge_bot_marks (
    repo text not null,
    kind text not null check (kind in ('judgement', 'outcome_claim', 'staging_claim', 'tree_claim')),
    number bigint,
    claimed_at timestamptz,
    half_cursor_at timestamptz,
    half_cursor_id uuid,
    -- mergebot.splitStaging creates at most two halves; zero denotes no cursor.
    -- squawk-ignore prefer-bigint-over-int
    half_cursor_ordinal integer,
    primary key (repo, kind)
);

insert into merge_bot_marks (repo, kind, number)
select repo, 'judgement', judgement from merge_bot_judgements;
insert into merge_bot_marks (repo, kind, claimed_at)
select repo, 'outcome_claim', claimed_at from merge_bot_outcome_claims;
insert into merge_bot_marks (repo, kind, claimed_at, half_cursor_at, half_cursor_id, half_cursor_ordinal)
select repo, 'staging_claim', claimed_at, half_cursor_at, half_cursor_id, half_cursor_ordinal from merge_bot_staging_claims;
insert into merge_bot_marks (repo, kind, claimed_at)
select repo, 'tree_claim', claimed_at from merge_bot_tree_claims;
