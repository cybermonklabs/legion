-- Store regional index verification separately from the chain's issued sequence.
create table codegraph_index_watermarks (
    test boolean not null,
    chain_id uuid not null,
    repo text not null,
    region text not null check (region in ('us-west1', 'us-central1')),
    bucket text not null check (bucket <> ''),
    verified_sequence bigint not null check (verified_sequence > 0),
    primary key (test, chain_id, repo, region, bucket),
    foreign key (test, chain_id) references codegraph_chains (test, chain_id)
);

grant select (test, chain_id, repo, region, bucket, verified_sequence) on codegraph_index_watermarks to dispatch_reader;
