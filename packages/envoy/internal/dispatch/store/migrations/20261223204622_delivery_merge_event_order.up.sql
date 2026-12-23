-- Order timeline merges against reopens by GitHub's updated_at, not by arrival time.
-- The nullable columns leave older writers compatible and do not rewrite any rows.
alter table pull_request_heads add column reopen_event_at timestamptz;
alter table delivery_pull_requests add column merge_event_at timestamptz;
