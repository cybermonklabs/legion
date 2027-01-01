-- Views must not read issue rows with their owner's policy exemption. The change of the view waits for each open
-- read of it, and later reads wait behind it, so a try gives up after three seconds and the runner tries again.
set local lock_timeout = '3s';

alter view public.graph_edges set (security_invoker = on);
