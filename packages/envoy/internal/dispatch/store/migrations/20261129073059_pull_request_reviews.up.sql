-- replaces: 20261129073059_pull_request_reviews.up.sql sha256:42027d81ba3ac4fd7c2f162dd60aac0d6746ec247a0e8dda648e9c907c2efecb
-- replaces: 20261129073059_pull_request_reviews.up.sql sha256:9f52586e45acd5e70ee05abdb201c5762333c0f856e4ce98abc8465ea646721b
-- replaces: 20261129073059_pull_request_reviews.up.sql sha256:e074e6e46cd8165e687448904728c6d0f2fa2f654d490983567a25360e638ffa
create table pull_request_reviews (
    repo text not null,
    number integer not null,
    reviewer text not null,
    review_id bigint not null,
    state text not null check (state in ('APPROVED', 'CHANGES_REQUESTED', 'DISMISSED')),
    commit_sha text not null,
    submitted_at timestamptz not null,
    write_access boolean not null default false,
    primary key (repo, number, reviewer)
);

create function merge_window_notify() returns trigger language plpgsql as $$
begin
    if exists (select from changed) then
        perform pg_notify('dispatch_merge_window', '');
    end if;
    return null;
end;
$$;

create trigger merge_window_notify_insert after insert on pull_request_reviews
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_update after update on pull_request_reviews
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_delete after delete on pull_request_reviews
    referencing old table as changed for each statement execute function merge_window_notify();
