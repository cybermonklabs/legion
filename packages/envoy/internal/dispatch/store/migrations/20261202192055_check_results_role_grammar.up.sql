-- A result stores the session's held role, or '' when it holds none. The previous check rejects
-- held roles with digits such as qa2; use the same grammar as issue_role_holders and IsRole.
--
-- This also narrows the check: it no longer admits controller or leading hyphens. Every release
-- since #6082, including legion-envoy-v35.95.0 (a4e50e0b), writes only '' or an issue role holder's
-- role. The preceding release and this one can therefore share the schema during a roll.
--
-- Rows written before #6082 that do not meet the new rule stay as they are. `not valid` does not
-- scan them, and check_results rows are not updated. The census treats dropping a constraint
-- without cascade and adding a CHECK NOT VALID as catalog-only (catalogOnlyAlterTable).
--
-- Once a result stores a role with a digit, restoring the old check would refuse that row.
alter table check_results
  drop constraint check_results_role_check,
  add constraint check_results_role_check
    check (role = '' or (role ~ '^[a-z][a-z0-9-]{0,31}$' and role <> 'controller')) not valid;
