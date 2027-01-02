-- replaces: 20261129192543_pull_request_window_checks.up.sql sha256:617ee031f188674d66b54a68c3a4b916d8fb2debce52bda2fa55f1b4e9b88c76
-- replaces: 20261129192543_pull_request_window_checks.up.sql sha256:14a701f0006ff435b44453ab64bf57e2123f29bef75c922c152ba4d8d53ad325
-- replaces: 20261129192543_pull_request_window_checks.up.sql sha256:1499660834efe3d61cf54580dffccbc0ad99983a1ba852ca8e1bab272f8c9ffe
create table pull_request_window_checks (
    repo text not null,
    number integer not null,
    head_sha text not null,
    settlement jsonb not null,
    failed_checks text[] not null,
    unread boolean not null default false,
    updated_at timestamptz not null default now(),
    primary key (repo, number, head_sha)
);

create trigger merge_window_notify_insert after insert on pull_request_window_checks
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_update after update on pull_request_window_checks
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_delete after delete on pull_request_window_checks
    referencing old table as changed for each statement execute function merge_window_notify();
