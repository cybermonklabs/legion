-- 20261202105835_near_copy_checks_asks.up.sql — record the ask repeat check's answers beside the
-- issue duplicate check's in near_copy_checks.
--
-- The ask repeat check runs the issue gate's near-copy read over answered question asks and
-- recorded decisions before an agent session creates an ask (dispatch://INFRA-7188/spec R1–R3).
-- Each row now names its kind ('issue', the default for every row written before this migration
-- and by the release before it, or 'ask'), carries ask_id (the written ask, null on an issue row
-- and on a refused ask) and artifact_id (the document of a project-document ask, null otherwise),
-- and keeps restricted_candidates (matches of another project or reserved to some readers within
-- the project, filtered to what each reader may read on every read route and never placed in
-- candidates, which the release before reads directly). The spec and target row checks become
-- kind-aware: an issue row keeps the rules of 20261115182525, and an ask row holds spec null and
-- ask_id null exactly on outcome 'refused'. read_stage also admits 'decisions', the step that
-- reads decision sections.
--
-- The release before this one names its own columns in every insert and select of near_copy_checks
-- (nearCopyCheckInsert, nearCopyCheckColumns), so it serves on this schema, writes kind = 'issue'
-- and restricted_candidates = '[]' by their defaults, leaves ask_id and artifact_id null, and
-- never reads restricted_candidates.
--
-- Every subcommand is catalog-only (pgmigrate's catalogOnlyAlterTable: add column with a constant
-- default or no default, drop constraint without cascade, add constraint ... check ... not valid),
-- so it is exempt from the census table size limit at any size, rewrites no existing row, and
-- holds near_copy_checks' ACCESS EXCLUSIVE lock for its catalog write alone under the runner's
-- lock_timeout (pgmigrate.LockTimeout, 5 s). Every existing row already satisfies the widened
-- checks, and every subsequent insert or update is validated against them. The identifier is the
-- UTC moment this was written, as `migrationid` requires of every migration past the numbered
-- series.
alter table near_copy_checks
  add column kind text not null default 'issue',
  add column ask_id uuid,
  add column artifact_id uuid,
  add column restricted_candidates jsonb not null default '[]'::jsonb,
  drop constraint near_copy_checks_check1,
  drop constraint near_copy_checks_check2,
  drop constraint near_copy_checks_read_stage_check,
  add constraint near_copy_checks_kind_check
    check (kind in ('issue', 'ask')) not valid,
  add constraint near_copy_checks_spec_check
    check ((kind = 'issue' and (outcome = 'refused') = (spec is not null)) or (kind = 'ask' and spec is null)) not valid,
  add constraint near_copy_checks_target_check
    check ((kind = 'issue' and (outcome = 'refused') = (issue_key is null)) or (kind = 'ask' and (outcome = 'refused') = (ask_id is null))) not valid,
  add constraint near_copy_checks_read_stage_check
    check (read_stage in ('connect', 'terms', 'keys', 'score', 'decisions')) not valid;
