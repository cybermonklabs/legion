-- A result stores the role its session holds, or '': for a result of no session, a session that
-- holds none, and, in a project that records proven sessions, a session the credential does not
-- prove or a role the daemon's publication did not prove (api's readIssueActorRole). The
-- previous check rejects held roles with digits such as qa2; use the same grammar as
-- issue_role_holders and IsRole.
--
-- This also narrows the check: it no longer admits controller or leading hyphens. Every release
-- since #6082, including legion-envoy-v35.95.0 (a4e50e0b), writes only '' or an issue role holder's
-- role. The preceding release and this one can therefore share the schema during a roll.
--
-- Rows written before #6082 that do not meet the new rule stay as they are. `not valid` does not
-- scan them, and check_results rows are not updated.
-- replaces: 20261202192055_check_results_role_grammar.up.sql sha256:95d87f5fa83077cfb92c29667f34b69cf99f49c3ac999791f067668645c43d65
-- replaces: 20261202192055_check_results_role_grammar.up.sql sha256:dc6e16efa1a95d93b24d72574308ca212f5535c76e8cc77a796436c2326aa17f
--
-- Once a result stores a role with a digit, the old check put back as a validated constraint
-- fails on that row. Put back `not valid`, it scans no stored row, but a VALIDATE of it fails on
-- that row, and so does an update of the row.
alter table check_results
  drop constraint check_results_role_check,
  add constraint check_results_role_check
    check (role = '' or (role ~ '^[a-z][a-z0-9-]{0,31}$' and role <> 'controller')) not valid;
