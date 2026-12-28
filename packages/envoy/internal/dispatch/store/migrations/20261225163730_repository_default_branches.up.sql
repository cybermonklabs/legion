-- Stores the latest default branch GitHub reported for each repository Dispatch resolves.
-- The table starts empty. A background pass and results reads populate it as GitHub answers.
-- The preceding release can serve with this table present and does not write to it.
create table repository_default_branches (
    repo text primary key,
    default_branch text not null,
    read_at timestamptz not null
);
