-- Views must not read issue rows with their owner's policy exemption.
alter view public.graph_edges set (security_invoker = on);
