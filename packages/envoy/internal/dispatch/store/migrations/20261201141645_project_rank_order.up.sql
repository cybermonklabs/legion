-- 20261201141645_project_rank_order.up.sql — the project's delivery-rank setting.
--
-- priority_first uses an issue's resolved priority, then its board rank.
-- board_rank_alone uses only its board rank. Dispatch reads null as priority_first.
-- No route writes the setting in this release.
--
-- The release before this one still inserts projects by naming its own columns.
-- Existing rows take null without a rewrite, and the check accepts null.
alter table projects
  add column rank_order text
  check (rank_order in ('priority_first', 'board_rank_alone'));
