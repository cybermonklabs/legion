-- replaces: 20261129073743_pull_request_window_facts.up.sql sha256:305963814a090589cdbea72cef30eab89bc7c0a9c70644200d1b099db84a7692
-- replaces: 20261129073743_pull_request_window_facts.up.sql sha256:feb4b3348f96981583ff6be153a393bbd495d67b3c2e57e3e77e120db9a26473
-- replaces: 20261129073743_pull_request_window_facts.up.sql sha256:5376a163b02d2d74eba72eb67a582c79ff05950bcaa49cd30d238300848a167c
create sequence merge_window_queue_requests;

create table pull_request_window_facts (
    repo text not null,
    number integer not null,
    head_sha text not null,
    draft boolean,
    queued boolean not null default false,
    queue_head text not null default '',
    queue_request bigint,
    queue_retry_at timestamptz,
    cross_repository boolean,
    stack_head text not null default '',
    stack_base text not null default '',
    stack_number integer,
    stack_base_ref text,
    unread text[] not null default '{}',
    event_at timestamptz,
    updated_at timestamptz not null default now(),
    primary key (repo, number)
);

create trigger merge_window_notify_insert after insert on pull_request_window_facts
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_update after update on pull_request_window_facts
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_delete after delete on pull_request_window_facts
    referencing old table as changed for each statement execute function merge_window_notify();
