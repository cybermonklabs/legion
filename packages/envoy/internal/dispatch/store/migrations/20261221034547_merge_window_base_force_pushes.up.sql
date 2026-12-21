-- A branch rewrite can change a pull request's merge base without a change to its head.
-- Keep the last force push separately from the saved list so an in-flight read cannot erase it.
-- The GitHub time and destination identify a replay; the database timestamps the invalidation
-- on the same clock the file reads use. Older builds ignore this new table during a roll.
create table merge_window_base_force_pushes (
    repo text not null,
    base_ref text not null,
    after_sha text not null,
    pushed_at timestamptz not null,
    invalidated_at timestamptz not null,
    primary key (repo, base_ref)
);
