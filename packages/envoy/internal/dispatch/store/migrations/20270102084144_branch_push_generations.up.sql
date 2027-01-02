-- A stored answer that a branch does not carry a commit may stand past five minutes without a new
-- GitHub comparison, while nothing that could change it has reached Dispatch since the last real ask.
--
-- branch_push_generations counts the pushes of each branch that the intake applied: the intake adds
-- one in the transaction that claims the push's delivery, so a repeated delivery adds nothing.
-- branch_commits keeps, beside each answer, when GitHub was last asked (asked_at) and the push and
-- repository generations read before that ask. An answer holds while both generations are the
-- same and for at most 55 minutes after asked_at. A null asked_at, as every row that the release
-- before this one wrote has, never holds, so such a row is read as before.
--
-- The release before this one neither reads nor writes the new table or columns, so it serves
-- beside this one while the release rolls (internal/dispatch/store/README.md, "Rolling releases").
-- The read role (dispatch_reader) reads the columns, which hold no credential.
set local lock_timeout = '3s';

alter table branch_commits
    add column asked_at timestamptz,
    add column push_generation bigint,
    add column repository_generation bigint;

create table branch_push_generations (
    repo text not null,
    branch text not null,
    generation bigint not null,
    primary key (repo, branch)
);

do $$
begin
    if exists (select from pg_roles where rolname = 'dispatch_reader') then
        grant select (asked_at, push_generation, repository_generation) on public.branch_commits to dispatch_reader;
        grant select (repo, branch, generation) on public.branch_push_generations to dispatch_reader;
    end if;
end $$;
