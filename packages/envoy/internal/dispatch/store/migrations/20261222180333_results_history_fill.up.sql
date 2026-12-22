create table results_history_fill (
    singleton boolean primary key default true check (singleton),
    since timestamptz not null,
    phase integer not null default 0 check (phase between 0 and 3),
    repo text not null default '' check (repo = lower(repo)),
    number integer not null default 0 check (number >= 0),
    commit_sha text not null default '',
    check ((phase = 1 and number = 0) or (phase <> 1 and commit_sha = '')),
    check (phase <> 3 or (repo = '' and number = 0))
);
