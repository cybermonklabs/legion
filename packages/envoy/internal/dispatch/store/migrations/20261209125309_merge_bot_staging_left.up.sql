-- census: 20261209125309_merge_bot_staging_left.census.sql
-- New state only: no existing table is read, locked or rewritten.
create table merge_bot_staging_left (
    repo text not null,
    staging uuid not null,
    number int not null,
    head text not null,
    issue_key text not null,
    reason text not null,
    run bigint not null,
    test text not null,
    primary key (repo, staging, number)
);

create index merge_bot_staging_left_excluded on merge_bot_staging_left (repo, number, head)
    where reason in ('own_failure', 'conflict');
