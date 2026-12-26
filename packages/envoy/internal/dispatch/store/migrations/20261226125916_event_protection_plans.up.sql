-- Event batches reuse protection plans without changing the caller's query planning.
alter function public.events_row_security_stamp() set plan_cache_mode = force_generic_plan;
