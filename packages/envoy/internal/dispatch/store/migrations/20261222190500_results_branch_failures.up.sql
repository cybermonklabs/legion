create table results_default_branch_failures (
    repo text primary key,
    failed_by text not null,
    failed_at timestamptz not null,
    failure text not null
);

create table results_branch_failures (
    repo text not null,
    branch text not null,
    sha text not null,
    compared_tip text,
    failed_by text not null,
    failed_at timestamptz not null,
    failure text not null,
    primary key (repo, branch, sha)
);
