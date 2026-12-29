-- This view preserves its caller's privileges and row policies. The change waits for the open reads of the view, and
-- later reads wait behind it, so a try gives up after three seconds and the runner tries again. Each view has a file
-- of its own: a try that holds one view and waits for another could end in a deadlock, which is not tried again.
set local lock_timeout = '3s';

alter view public.pull_request_serving_window_checks set (security_invoker = on);
