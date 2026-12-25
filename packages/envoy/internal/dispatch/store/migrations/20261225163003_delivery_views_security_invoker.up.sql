-- 20261225163003_delivery_views_security_invoker.up.sql: the merge window's and the CI record's
-- views read their tables as the role that queries them, for the reason that
-- 20261225163002_graph_edges_security_invoker gives. A function that a view calls runs as that role
-- too: ci_window_evidence_current, in pull_request_serving_window_checks, reads six tables of the CI
-- record.
--
-- This writes each view's options in the catalog, under an ACCESS EXCLUSIVE lock on the view alone.
-- The release before this one reads the views as the tables' owner, whose rows are the same, and an
-- image rollback needs no change here.
alter view public.merge_window_current_file_lists set (security_invoker = on);
alter view public.ci_repair_needs set (security_invoker = on);
alter view public.ci_lane_serving set (security_invoker = on);
alter view public.pull_request_serving_window_checks set (security_invoker = on);
alter view public.ci_receipt_uncovered set (security_invoker = on);
