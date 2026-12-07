-- 20261207080701 creates the deferred constraint trigger on issues that recomputes a moved issue's
-- subtree of priority_members and its immediate twin, which sets a transaction-local setting: it
-- reads no existing row, refuses none and rewrites none. Rows whose chain a project move changed
-- before the trigger existed are written by the boot pass (store.PriorityMembersChainFill) whose
-- progress row 20261207080702 creates.
select 0;
