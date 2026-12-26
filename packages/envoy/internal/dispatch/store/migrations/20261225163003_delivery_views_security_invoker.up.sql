-- Request-readable views preserve the caller's privileges and row policies.
alter view public.merge_window_current_file_lists set (security_invoker = on);
alter view public.ci_repair_needs set (security_invoker = on);
alter view public.ci_lane_serving set (security_invoker = on);
alter view public.pull_request_serving_window_checks set (security_invoker = on);
alter view public.ci_receipt_uncovered set (security_invoker = on);
