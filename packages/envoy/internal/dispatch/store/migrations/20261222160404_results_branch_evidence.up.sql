create table results_default_branches (
    repo text primary key,
    branch text not null,
    observed_at timestamptz not null
);

create table results_branch_tips (
    repo text not null,
    branch text not null,
    tip text,
    observed_at timestamptz not null,
    primary key (repo, branch)
);

alter table branch_commits add column compared_tip text;
