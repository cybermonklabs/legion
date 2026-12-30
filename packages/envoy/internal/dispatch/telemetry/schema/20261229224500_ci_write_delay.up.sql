-- How long the CI lane's messages waited to be stored: for each kind of delivery and each minute
-- rows were written in, their count, the newest write, the newest and the oldest latest receipt,
-- and the median and largest time from latest receipt to write. A row's received_at is the receipt
-- of the copy it was written from: a delivery received again is a second copy with a later receipt,
-- which a merge keeps, so no time here is proved to be a first arrival. events.bus_freshness, which
-- this migration leaves as it is, shows only when rows were written, so a reader that is hours
-- behind and still writing looks fresh there. A minute with no write has no row here: the view
-- compares no time with now, because the store cannot tell a quiet stream from a stopped reader.
-- Each table's rows are filtered as their _public view filters them, in the PREWHERE, before any
-- condition of a reader (20261227173000 and 20261229030000 say why, and why each read has the
-- unused apart).
CREATE OR REPLACE VIEW events.ci_write_delay
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT
    'ENVOY_CI_EVENTS' AS stream,
    'ci' AS lane,
    kind,
    toDateTime(toStartOfMinute(written_at), 'UTC') AS minute,
    count() AS row_count,
    max(written_at) AS newest_written_at,
    max(received_at) AS newest_latest_receipt_at,
    min(received_at) AS oldest_latest_receipt_at,
    quantileExactInclusive(0.5)(dateDiff('millisecond', received_at, written_at)) / 1000 AS p50_latest_receipt_delay_seconds,
    max(dateDiff('millisecond', received_at, written_at)) / 1000 AS max_latest_receipt_delay_seconds
FROM (
    WITH rowNumberInAllBlocks() AS apart
    SELECT 'workflow_job' AS kind, received_at, written_at
    FROM events.ci_jobs
    PREWHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
        AND repository NOT IN (SELECT repository FROM events.private_repositories)
    UNION ALL
    WITH rowNumberInAllBlocks() AS apart
    SELECT 'workflow_run' AS kind, received_at, written_at
    FROM events.ci_runs
    PREWHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
        AND repository NOT IN (SELECT repository FROM events.private_repositories)
    UNION ALL
    WITH rowNumberInAllBlocks() AS apart
    SELECT 'marker' AS kind, received_at, written_at
    FROM events.ci_markers
    PREWHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
        AND repository NOT IN (SELECT repository FROM events.private_repositories)
)
GROUP BY kind, minute;

GRANT ON CLUSTER events SELECT ON events.ci_write_delay TO legion_reader, legion_dispatch_reader;
