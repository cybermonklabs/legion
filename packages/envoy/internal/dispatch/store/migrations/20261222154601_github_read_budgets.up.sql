create table github_read_budgets (
    scope text primary key,
    sends timestamptz[] not null
);
