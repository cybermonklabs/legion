-- 20261128161114_check_results_no_role.up.sql
-- replaces: 20261128161114_check_results_no_role.up.sql sha256:ab3543891b62dc087f77a1c1d36dd21a31db5e667d94120948043aadfffb8dba
-- INFRA-3994: a result's stored role is the role its session holds on the recording issue, as
-- the Legion daemon published it (issue_role_holders at this release, issue_role_session_holders
-- since 20261203183106), never the role the request names. A session or a person that holds no
-- role of the issue records its result with no role, stored as the empty string
-- (api/issue_role_holders.go, readIssueActorRole). The role check of 20261102122200_check_results
-- refuses '', so it is widened to take it beside every role it took.
--
-- The statement widens what the schema allows and narrows nothing, which a rolling update
-- requires (`internal/dispatch/store/README.md`): the release before
-- this one writes only roles of a-z and -, which this check still takes, so the two builds run
-- against it at once. The check is dropped without `cascade` and added back `not valid`, which
-- records it for every row written from now on without reading a stored one: no stored row can
-- fail a check wider than the one it was written under, so the read a validation makes would find
-- nothing.
--
-- DROP CONSTRAINT without CASCADE and ADD CHECK NOT VALID change only the catalog.
-- Each takes ACCESS EXCLUSIVE on check_results for the catalog write under the runner's
-- lock timeout. No row is refused or rewritten.
-- replaces: 20261128161114_check_results_no_role.up.sql sha256:cf5dbd8c4487f1d6ae21e83beb68db8965616e75a77d608730c6711edf68e09d
-- replaces: 20261128161114_check_results_no_role.up.sql sha256:db775c53ac2effd8e3ac29ccb3412f9665cda388f93a44b098f0700d04ab0bd8
--
-- Rolling back past this migration is an image rollback alone while no row carries the role '';
-- once one does, an earlier build reads such a row and prints its role as empty, and the check has
-- to stay as this migration leaves it: putting the narrower one back refuses those rows.
--
-- `check_results_role_check` is the constraint widened here. The record route also stores the empty
-- role for a session whose credential does not prove it on a project that records proven sessions.
alter table check_results
  drop constraint check_results_role_check,
  add constraint check_results_role_check
    check (role = '' or role ~ '^[a-z-]{1,32}$') not valid;
