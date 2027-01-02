-- replaces: 20261204124950_issue_sessions.up.sql sha256:1736b5b9b31a42115e149ba7363096911db698eb43d91a2d6aec9d322507b1c4
-- replaces: 20261204124950_issue_sessions.up.sql sha256:0ef87d57b33c3310a40086f1d52f8a13805870bb5196b4794aa1e57a27458c20
-- replaces: 20261204124950_issue_sessions.up.sql sha256:162ab3c4abbd92bdcb315b747592817063a8a10837450776d8f824b44e1eed78
create table issue_sessions (
    issue_key text not null,
    session_id text not null,
    first_at timestamptz not null,
    primary key (issue_key, session_id)
);
