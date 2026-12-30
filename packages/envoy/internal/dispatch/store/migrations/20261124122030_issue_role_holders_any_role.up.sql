-- replaces: 20261124122030_issue_role_holders_any_role.up.sql sha256:2be4f0b666c18d937faae47240152e24e02af8fe5a6ce74b72845a69ebd134af
-- replaces: 20261124122030_issue_role_holders_any_role.up.sql sha256:d06bc1f2e023b191a9f293c792923d099d874aa0f20af32bb28ac4776a6ca7a2
-- replaces: 20261124122030_issue_role_holders_any_role.up.sql sha256:a984fed1e3a4970fb117388890f2ce365121306073a2e775ad5cdc62dc848003
-- replaces: 20261124122030_issue_role_holders_any_role.up.sql sha256:47b6b6764122723c7ab2891aec1e1b3bc5053faa35a9bfff1e538f968808b0ed
-- Rollback is an image rollback alone while no row
-- names a role outside the six; once one does, that row is deleted, or the check widened again by
-- hand, before an earlier set is restored.
alter table issue_role_holders
  drop constraint issue_role_holders_role_check,
  add constraint issue_role_holders_role_check
    check (role ~ '^[a-z][a-z0-9-]{0,31}$' and role <> 'controller') not valid;
