-- 20261230080601_ci_lane_cover_positions.up.sql
--
-- The position of each cover on the CI lane's notification stream, so a cover ends only the holds
-- of its head written before it, and a hold a later backfill run writes, such as a
-- --statuses-only run's hold of a status list it stopped at 10 pages, holds the head until a later
-- cover. Only the CI-lane intake writes this table (internal/dispatch/cievents,
-- LaneStartCoverHandler).
--
-- ci_lane_covers.stream_epoch, stream_seq: the lane_start_cover message's own position on the
-- notification stream, epoch first. A cover ends a hold (ci_lane_head_kind_holds) whose read_epoch
-- and read_seq, the position when the run that holds the head began, are before it; a later cover
-- of the same activation and head takes the row's place (covered_at, covered_delivery and the
-- position). Null where the release before recorded the cover: such a cover ends only the holds
-- that have no position.
--
-- New nullable columns: nothing existing is rewritten. Adding them takes an ACCESS EXCLUSIVE lock on
-- ci_lane_covers for the catalog change alone, which holds off its reads and writes for that
-- moment. The release before neither reads nor writes them, so it rolls beside this one
-- (internal/dispatch/store/README.md, "Rolling releases"). Its down file drops them; the release
-- before reads neither. The read role (dispatch_reader) reads both.
alter table ci_lane_covers add column stream_epoch bigint, add column stream_seq bigint;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (stream_epoch, stream_seq) on public.ci_lane_covers to dispatch_reader;
  end if;
end
$$;
