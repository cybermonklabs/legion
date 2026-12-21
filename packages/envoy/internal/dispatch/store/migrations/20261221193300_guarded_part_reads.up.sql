-- 20261221193300_guarded_part_reads.up.sql
--
-- The read of the creation hold that judged a guarded part, kept on the part's markers
-- (doc_guarded_ranges, migration 20261209061329): a room stores a page's part that may hold a
-- block other than a paragraph only once a read of the creation hold allows it, and the part then
-- lands whatever the hold is when its predecessor arrives, writing the
-- dispatch-first-widened-content/v1 line of that read where it gives its document its first widened
-- content (docs.Service.storeParked, the room's apply check). A marker carries what that read saw:
--
--   read_rows      each Legion daemon legion_settings named, as a JSON array of {"project",
--                  "contract" (a number or null), "lapsed"}, the line's rows;
--   read_declared  every recorded declaration, as a JSON array of {"project", "contract"}, the
--                  line's declared;
--   read_at        the time the read judged the daemons' leases at.
--
-- All three are null on a marker no read judged: one the release before this one stored, and one
-- of a part that holds no block other than a paragraph. Such a part is judged by the hold when it
-- lands. The insert of a part's markers writes the three (docs.insertGuardedRangesStatement), and
-- the statement that keeps a partly landed marker's remainder copies them to it
-- (docs.deleteLandedRangesStatement). A room's load and catch-up read them beside the ranges.
--
-- The columns are new, nullable and carry no default, so the release before this one, which
-- neither reads nor writes them, stores its markers with all three null and serves beside this
-- one while the release rolls. No column holds a credential. Rolling back past it is an image
-- rollback alone: the earlier build ignores the columns.
alter table doc_guarded_ranges
    add column read_rows jsonb,
    add column read_declared jsonb,
    add column read_at timestamptz;
