-- Bind the retirement marker to the run that wrote it. Keep legacy timestamps for audit;
-- they cannot identify a completed run, and the scheduler checks the address again.
alter table codegraph_chains add column retirement_run_id uuid;
grant select (retirement_run_id) on codegraph_chains to dispatch_reader;
