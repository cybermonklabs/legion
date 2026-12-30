-- replaces: 20261129073547_merge_window_repositories.up.sql sha256:fcd294b5e0de717bcdb6072c042f1062e6f499879c71df7d9f0a188187b68cb0
-- replaces: 20261129073547_merge_window_repositories.up.sql sha256:25011d492ba34f770cc01dd3843690f737b54cac7b791230b87b2c891aabc809
-- replaces: 20261129073547_merge_window_repositories.up.sql sha256:ad177dd464b3d73dec93c0f6ad1415ab60dfacd96430f0ecd733335829e79cb0
create table merge_window_repositories (
    repo text primary key,
    default_branch text not null,
    base_sha text not null,
    required_checks text[] not null,
    read_at timestamptz not null
);

create trigger merge_window_notify_insert after insert on merge_window_repositories
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_update after update on merge_window_repositories
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_delete after delete on merge_window_repositories
    referencing old table as changed for each statement execute function merge_window_notify();
