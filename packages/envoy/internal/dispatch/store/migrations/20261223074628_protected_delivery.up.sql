-- Record the protection configured for a repository and the outcome of each finalized pull request.
-- A recorded proposal that cannot own the receipt must not prevent another issue from binding it.
alter table work_pr_bindings drop constraint work_pr_bindings_pkey,
    add primary key (repo, number, issue_key),
    add column claims_receipt boolean not null default true;
create unique index work_pr_bindings_receipt on work_pr_bindings (repo, number) where claims_receipt;

create table repository_protected_bases (
    repo text not null,
    base_ref text not null,
    source text not null,
    primary key (repo, base_ref, source)
);

create unique index repository_protected_bases_default on repository_protected_bases (repo)
    where source = 'github_default';

create table work_pr_finalized (
    issue_key text references issues(key) on delete set null,
    repo text not null,
    number bigint not null,
    task_id text,
    outcome text not null,
    merged_commit text,
    base_ref text not null,
    protected_base boolean not null,
    obligation_id uuid,
    owner_revision bigint not null default 0,
    primary key (repo, number)
);

create index work_pr_finalized_issue on work_pr_finalized (issue_key, repo, number);

create index work_pr_finalized_unprotected on work_pr_finalized (repo, base_ref)
    where outcome = 'merged' and not protected_base;

create table repository_protected_base_reads (
    repo text primary key,
    retry_at timestamptz,
    last_error text
);

create index repository_protected_base_reads_due
    on repository_protected_base_reads (retry_at, repo) where retry_at is not null;

create function queue_repository_protected_base_read() returns trigger language plpgsql as $$
declare
    repository text;
begin
    if tg_table_name = 'projects' then
        if tg_op = 'UPDATE' and old.default_repo is not distinct from new.default_repo then return new; end if;
        repository := lower(new.default_repo);
    elsif tg_table_name = 'issues' then
        if tg_op = 'UPDATE' and old.repo is not distinct from new.repo then return new; end if;
        repository := lower(new.repo);
    else
        if tg_op = 'UPDATE' and old.default_branch is not distinct from new.default_branch then return new; end if;
        repository := lower(new.repo);
    end if;

    if repository <> '' and (tg_table_name = 'merge_window_repositories' or not exists (
        select from repository_protected_bases where repo = repository and source = 'github_default'
    )) then
        insert into repository_protected_base_reads (repo, retry_at)
        values (repository, clock_timestamp())
        on conflict (repo) do update set retry_at = excluded.retry_at
            where tg_table_name = 'merge_window_repositories'
               or (tg_table_name = 'projects' and repository_protected_base_reads.retry_at is null);
        if found then
            perform pg_notify('dispatch_protected_base_reads', '');
        end if;
    end if;
    return new;
end;
$$;

create trigger queue_project_protected_base_read after insert or update of default_repo on projects
    for each row execute function queue_repository_protected_base_read();
create trigger queue_issue_protected_base_read after insert or update of repo on issues
    for each row execute function queue_repository_protected_base_read();
create trigger queue_merge_window_protected_base_read after insert or update of default_branch on merge_window_repositories
    for each row execute function queue_repository_protected_base_read();
insert into repository_protected_base_reads (repo, retry_at)
select repo, clock_timestamp() from (
    select lower(default_repo) as repo from projects
    union select lower(repo) from issues
    union select lower(repo) from merge_window_repositories
) configured where repo <> '';
