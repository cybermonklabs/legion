-- replaces: 20261102122400_default_branch_commits.up.sql sha256:24a3bb0ff485363e05491598f79e3c695965cc08f80104135d082f97b3c7b72c
-- replaces: 20261102122400_default_branch_commits.up.sql sha256:5ce4ec9706d09a42f3e123b08f14e3542fbae4a7108173de7954f8c4b0e2c8ca
-- replaces: 20261102122400_default_branch_commits.up.sql sha256:ae8174ecbdbef167636ad88f60c8c4bf6fcc34dde375e0efae1248c60c26d7a1
-- replaces: 20261102122400_default_branch_commits.up.sql sha256:d357bfaf4fb06e2d5be3ea94792782c4850305ab1df9b3c1affc267f9050d0df
create table default_branch_commits (
    repo text not null,
    sha text not null,
    on_default boolean not null,
    checked_at timestamptz not null default now(),
    primary key (repo, sha)
);
