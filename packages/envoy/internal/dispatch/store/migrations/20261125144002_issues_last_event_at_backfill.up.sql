-- replaces: 20261125144002_issues_last_event_at_backfill.up.sql sha256:e6e7eeae9f03190d03735cba3ff6f62c4ba6f848ed96d0d2e35034fdf9520d86
-- replaces: 20261125144002_issues_last_event_at_backfill.up.sql sha256:1edaa90b7d0172f3bb2b825c7d558f20673e636af5f835d5558429932b0555bc
-- replaces: 20261125144002_issues_last_event_at_backfill.up.sql sha256:f51fe8602b75d0e9773422eb960e38fe8f8104cdbfcbbe4117493ae26a1a816e
with unfilled as materialized (
  select key
  from issues
  where last_seq > 0 and last_event_at_seq is distinct from last_seq
  for no key update skip locked
)
update issues
set (last_event_at, last_event_at_seq) = (
  select e.created_at, e.seq
  from events e
  where e.issue_key = issues.key and e.seq = issues.last_seq
)
from unfilled
where issues.key = unfilled.key;
