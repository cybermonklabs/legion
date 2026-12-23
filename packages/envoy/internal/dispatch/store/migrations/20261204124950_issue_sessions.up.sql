-- replaces: 20261204124950_issue_sessions.up.sql sha256:1736b5b9b31a42115e149ba7363096911db698eb43d91a2d6aec9d322507b1c4
-- 20261204124950_issue_sessions.up.sql
--
-- Each (issue, session) pair that a session event has named, with the earliest created_at among
-- the session's events on that issue (dispatch://INFRA-7766). legion's narrow readSessionIssues
-- and the role-events read it serves for legion/metrics read this table by its primary key
-- (issue_key, session_id) instead of scanning every event of each tree in events on every pass of
-- the Legion facts consumer.
--   issue_key       the issue the event belongs to (non-null events.issue_key).
--   session_id      the session actor's id (events.actor->>'id' where actor->>'kind' = 'session').
--   first_at        the earliest events.created_at of a session event for this pair.
--
-- Migration 20261204124951's triggers keep this table in step with events from that migration's
-- commit on, and store.FillIssueSessions (progress row in 20261204124952) fills it for events
-- stored before the triggers, as a release pass after the migrations, in `envoy-dispatch migrate`
-- or a boot with DISPATCH_MIGRATE_STEP off (cmd/dispatch/release_passes.go). Expected size on
-- production (2026-12-04): about 90,000 pairs (about 21 session events a pair over INFRA's 10
-- largest trees), about 15 MB with its primary key.
--
-- One new table with no foreign key.
-- The release before this one neither reads nor writes it, so the two builds run over it together
-- (internal/dispatch/store/README.md), and rolling back past it is an image rollback
-- alone.
-- replaces: 20261204124950_issue_sessions.up.sql sha256:0ef87d57b33c3310a40086f1d52f8a13805870bb5196b4794aa1e57a27458c20
-- replaces: 20261204124950_issue_sessions.up.sql sha256:162ab3c4abbd92bdcb315b747592817063a8a10837450776d8f824b44e1eed78

create table issue_sessions (
    issue_key text not null,
    session_id text not null,
    first_at timestamptz not null,
    primary key (issue_key, session_id)
);
