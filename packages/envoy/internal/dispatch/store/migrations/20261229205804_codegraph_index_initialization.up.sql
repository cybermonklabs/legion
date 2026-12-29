-- Store positive regional index readback and admit the unsequenced initializer Job.
alter table codegraph_chains add column indexes_initialized_at timestamptz;
grant select (indexes_initialized_at) on codegraph_chains to dispatch_reader;

alter table codegraph_runs
    -- The same statement replaces the kind check, and the sequence check still applies.
    -- squawk-ignore ban-drop-constraint
    drop constraint codegraph_runs_kind_check,
    add constraint codegraph_runs_kind_check check (
        kind in ('update', 'full', 'initialize-index', 'list', 'withdraw', 'bucket-gc', 'retire', 'fetch-probe')
    ) not valid;
