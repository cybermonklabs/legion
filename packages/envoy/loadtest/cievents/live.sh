# shellcheck shell=bash

live_snapshot() {
  pg_url_run "$1" psql -X -qAt -v ON_ERROR_STOP=1 3<"$2" << 'SQL'
BEGIN ISOLATION LEVEL REPEATABLE READ;
CREATE TEMP TABLE live_sends (delivery text, kind text, sent_at timestamptz) ON COMMIT DROP;
\copy live_sends FROM '/dev/fd/3'
SELECT json_build_object('count', count(*), 'pending', count(*) FILTER (WHERE NOT done),
  'oldest_seconds', coalesce(extract(epoch FROM transaction_timestamp() - min(sent_at) FILTER (WHERE NOT done)), 0))
FROM (
  SELECT l.*, EXISTS (SELECT 1 FROM applied_deliveries a WHERE a.delivery_id = l.delivery
      AND a.effect = CASE l.kind WHEN 'workflow_job' THEN 'ci_workflow_job' WHEN 'check_run' THEN 'ci_check_run' END
      AND NOT EXISTS (SELECT 1 FROM ci_event_held h WHERE h.delivery_id = a.delivery_id AND h.effect = a.effect))
    OR EXISTS (SELECT 1 FROM ci_event_parked p WHERE p.delivery = l.delivery) AS done
  FROM live_sends l
) s;
COMMIT;
SQL
}
