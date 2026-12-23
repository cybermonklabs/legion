-- Record the protection configured for a repository and the outcome of each finalized pull request.
create table repository_protected_bases (
    repo text not null,
    base_ref text not null,
    source text not null,
    primary key (repo, base_ref, source)
);

create unique index repository_protected_bases_default on repository_protected_bases (repo)
    where source = 'github_default';

create table work_pr_finalized (
    issue_key text not null references issues(key) on delete cascade,
    repo text not null,
    number bigint not null,
    task_id text,
    outcome text not null,
    merged_commit text,
    base_ref text not null,
    protected_base boolean not null,
    obligation_id uuid,
    primary key (repo, number)
);

create index work_pr_finalized_issue on work_pr_finalized (issue_key, repo, number);
