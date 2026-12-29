-- The first uniform-fleet pass claims this row and owes the unchecked historical moves in one
-- statement. It counts their installation and guard requests against the shared pass budget.
-- Existing debts keep their revisions. The previous release can still write its named columns.
alter table pull_request_moves_owed add column historical boolean not null default false;

create table pull_request_moves_seed (
    singleton boolean primary key default true check (singleton)
);
