-- replaces: 20261124122030_issue_role_holders_any_role.up.sql sha256:2be4f0b666c18d937faae47240152e24e02af8fe5a6ce74b72845a69ebd134af
--
-- 20261124122030_issue_role_holders_any_role.up.sql — a role holder of a role beyond Legion's six.
--
-- An issue's plan defines roles of its own in `plan_role` blocks, and a repository's role files
-- (`.legion/roles/<role>.md`) define more; a step of the plan names one as it names Legion's six.
-- When this migration shipped, a deployment defined such roles in its settings (`roles`), a key
-- the daemon's settings loader refuses; the daemon published
-- through PUT /api/v1/issues/{key}/role-holders (api/issue_role_holders.go) the session of each
-- live claim of an issue, whatever its role, and the check 20261116163813 put on
-- issue_role_holders.role named the six alone, so the route refused the whole set of an issue
-- with a live claim of such a role, and the daemon dropped it. The daemon now publishes through
-- PUT /api/v2/issues/{key}/role-holder-session-set.
-- The route takes a role of the role grammar but the controller's (legionclaim.IsRole), and
-- this check takes the same names: `^[a-z][a-z0-9-]{0,31}$`, other than `controller`, which is the
-- project's role and no issue's.
--
-- The check widens what the table takes and narrows nothing, so it rolls
-- (`internal/dispatch/store/README.md`): the release before this one
-- writes only the six, each a name of the grammar, and reads a stored role as text, ordering a
-- role it does not list last. It is dropped without `cascade` and added back `not valid`, which
-- records the check for every row written from now on and reads no stored row: every stored row
-- was written under the narrower check, which no name of it can fail. The one statement takes
-- ACCESS EXCLUSIVE on issue_role_holders under the runner's lock timeout and holds it until the
-- migration's transaction commits with its version record, and refuses and rewrites no row.
-- Rollback is an image rollback alone: the release
-- before reads a row of a role outside the six as it reads any stored role. Putting the check of
-- the six back by hand, as a validated check, first needs each row of a role outside the six
-- deleted.
-- replaces: 20261124122030_issue_role_holders_any_role.up.sql sha256:d06bc1f2e023b191a9f293c792923d099d874aa0f20af32bb28ac4776a6ca7a2
-- replaces: 20261124122030_issue_role_holders_any_role.up.sql sha256:a984fed1e3a4970fb117388890f2ce365121306073a2e775ad5cdc62dc848003
-- replaces: 20261124122030_issue_role_holders_any_role.up.sql sha256:47b6b6764122723c7ab2891aec1e1b3bc5053faa35a9bfff1e538f968808b0ed
alter table issue_role_holders
  drop constraint issue_role_holders_role_check,
  add constraint issue_role_holders_role_check
    check (role ~ '^[a-z][a-z0-9-]{0,31}$' and role <> 'controller') not valid;
