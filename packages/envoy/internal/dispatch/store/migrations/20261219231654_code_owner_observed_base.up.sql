-- A CODEOWNERS read is usable only at the base head that the window last observed. The default
-- is unknown for rows written by an older build; the next reconcile reads each branch again.
-- This expands the table without changing the older build's reads or writes during a roll.
alter table merge_window_base_code_owners
    add column observed_base_sha text not null default '';

-- Each distinct branch push advances that ref's counter, even before a repository or owner row
-- exists. A reconcile uses it to fence its queue and CODEOWNERS observations independently.
create sequence merge_window_push_generation_seq;

create table merge_window_push_generations (
    repo text not null,
    base_ref text not null,
    generation bigint not null,
    primary key (repo, base_ref)
);
