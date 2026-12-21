-- 20261221082333_ci_lane_start.up.sql
--
-- The CI lane's first start and the heads open then (INFRA-7179 spec v23, ruling 2's terms): a
-- head the backfill may read when the lane first starts is not whole until a backfill read made
-- after that start covers it, its check runs, suites and workflow runs and its status list to the
-- list's end within 10 pages. Only the CI-lane intake writes these tables
-- (internal/dispatch/cievents, from internal/dispatch/delivery's CI-lane intake).
--
-- ci_lane_start: the first stored position of each durable, once.
--   durable              the durable (dispatch-ci).
--   started_at           the commit time of the transaction that recorded it: the intake's first
--                        stored position, or, for an intake whose position was stored by a build
--                        that kept no start, the first watch of a build that does.
--   stream_epoch, stream_seq
--                        that position: the stream's epoch and the last sequence the durable had
--                        applied then. A backfill read covers a head only where its boundary (the
--                        stream's last sequence when the read began) is at or after it, epoch first.
--
-- ci_lane_start_heads: the heads the backfill may read at that start (ruling 2's scope): each open
-- pull request's current head and its former heads, and the head of each pull request merged in
-- the 30 days before, by coalesce(merged_at, event_at). A merge-group head is none of them.
--   repo                 the repository, owner/name, lower case (the intake writes lower(repo)).
--   head_sha             the commit.
--   covered_at, covered_delivery
--                        the publish time and message id of the backfill's lane_start_cover answer
--                        that covered the head; null while it is not covered, and the head reads
--                        not whole (cievents.GapLaneStart).
--
-- Two new tables: nothing existing is read or rewritten, and the release before this one neither
-- reads nor writes them, so it rolls beside this one (internal/dispatch/store/README.md, "Rolling
-- releases"). Its down file drops them; the release before reads none of their facts.
create table ci_lane_start (
    durable text primary key,
    started_at timestamptz not null,
    stream_epoch bigint not null,
    stream_seq bigint not null
);

create table ci_lane_start_heads (
    repo text not null,
    head_sha text not null,
    covered_at timestamptz,
    covered_delivery text,
    primary key (repo, head_sha)
);
