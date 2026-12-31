-- replaces: 20261130131123_pull_request_reads_owed.up.sql sha256:080f34d75cf8a42541b5b57aa45bfa943107a02159d9ed961a055e2607246de9
-- replaces: 20261130131123_pull_request_reads_owed.up.sql sha256:59955e31b2683fcc9d439bb472b5c4a1e96cf3ee46490b3a9206b414892f6ae3
-- replaces: 20261130131123_pull_request_reads_owed.up.sql sha256:efc4af759bd69e97f8a29e0ce1952c832c3bc77fbf65d6af85e086dc1c9f2286
create table pull_request_reads_owed (
    repo text not null,
    number integer not null,
    reason text not null check (reason in ('failure', 'refusal')),
    reads integer not null default 0,
    owed_at timestamptz not null default now(),
    revision bigserial,
    primary key (repo, number)
);

create index pull_request_reads_owed_order on pull_request_reads_owed (reason, reads, owed_at, repo, number);
