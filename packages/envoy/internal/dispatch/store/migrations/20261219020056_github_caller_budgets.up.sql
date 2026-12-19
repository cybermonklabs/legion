-- One caller kind's budget of GitHub REST calls on one installation, which every Dispatch process
-- spends from: ratelimit.CallerBudget.Take reads and conditionally writes calls and at before
-- githubapp.Client sends a REST call of that caller (WithCallerBudget). calls is the budget's
-- token bucket as it stood at at, by the database's clock.
-- Rollout: a new table that older builds ignore. Rolling back leaves it unread.
create table github_caller_budgets (
    caller text not null,
    scope text not null,
    calls double precision not null,
    at timestamptz not null,
    primary key (caller, scope)
);
