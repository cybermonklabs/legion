-- Records a refusal or an unread default-branch lookup for a repository whose branch is unknown.
-- Both writers take the existing per-repository branch lock before deciding which row to keep.
-- A successful observation clears its outcome in the same transaction, including on an older server.
-- An image rollback can leave this migration in place. The down script removes the outcome history.
create table repository_default_branch_outcomes (
    repo text primary key check (repo = lower(repo)),
    outcome text not null check (outcome in ('refused', 'unread')),
    refused_cause text,
    unread_reason text check (unread_reason in ('read_failed', 'read_bound')),
    failure text,
    failed_by text,
    observed_at timestamptz not null,
    source text not null check (source in ('pull_request', 'push', 'repository_read', 'result_write')),
    check ((outcome = 'refused') = (refused_cause is not null)),
    check ((outcome = 'unread') = (unread_reason is not null)),
    check ((unread_reason is not distinct from 'read_failed') = (failure is not null)),
    check (outcome = 'unread' or failed_by is null)
);

create function settle_repository_default_branch_outcome() returns trigger
language plpgsql set search_path = public, pg_catalog as $$
begin
    perform pg_advisory_xact_lock(hashtextextended('dispatch.repository-default-branch:' || lower(new.repo), 0));
    if tg_table_name = 'repository_default_branches' then
        delete from repository_default_branch_outcomes where repo = lower(new.repo);
    elsif exists (select from repository_default_branches where repo = new.repo) then
        return null;
    end if;
    return new;
end;
$$;

create trigger settle_repository_default_branch
before insert on repository_default_branches
for each row execute function settle_repository_default_branch_outcome();

create trigger store_repository_default_branch_outcome
before insert on repository_default_branch_outcomes
for each row execute function settle_repository_default_branch_outcome();
