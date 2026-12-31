alter table codegraph_chains
    add column replacement_hold_until timestamptz,
    add constraint codegraph_chains_test_replacement_hold check (test or replacement_hold_until is null) not valid;

alter table codegraph_engines
    add column retirement_hold_until timestamptz,
    add constraint codegraph_engines_test_retirement_hold check (test or retirement_hold_until is null) not valid;

alter table codegraph_attempts add column job_create_started_at timestamptz;

update codegraph_attempts a set job_create_started_at = coalesce(a.job_created_at, a.created_at)
from codegraph_runs r
where a.run_id = r.run_id and r.test and a.finished_at is null
  and r.kind in ('update', 'full', 'retire', 'bucket-gc', 'withdraw')
  and (a.job_created_at is not null or a.request ? 'JobManifest');

grant select (replacement_hold_until) on codegraph_chains to dispatch_reader;
grant select (retirement_hold_until) on codegraph_engines to dispatch_reader;
grant select (job_create_started_at) on codegraph_attempts to dispatch_reader;
