-- Keep the merge controller's unresolved weekly failures and pending submission across restarts.
create table merge_bot_weekly_reds (
    repo text primary key,
    version bigint not null,
    state jsonb not null
);
