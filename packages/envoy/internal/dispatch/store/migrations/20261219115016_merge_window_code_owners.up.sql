-- replaces: 20261219115016_merge_window_code_owners.up.sql sha256:d0ce0397595f156ff154f9ffc8510bc129f40ef494df7dfe1612f87bba839f84
-- replaces: 20261219115016_merge_window_code_owners.up.sql sha256:7a8fd89307f2ca1f1d1d1fd68ab43a7a31d4be43b193f6aceae7b9a74e1b9e6b
-- replaces: 20261219115016_merge_window_code_owners.up.sql sha256:786b76b9fe19926a39f72913b819585e9ea9a2f0098a53a77ee0ffd268bb92a4
alter table merge_window_repositories
    add column required_approving_review_count bigint not null default 0,
    add column require_code_owner_review boolean not null default false,
    add column require_last_push_approval boolean not null default false,
    add column required_review_thread_resolution boolean not null default false,
    add column required_reviewers boolean not null default false,
    add column reviews_read boolean not null default false;

alter table merge_window_repositories alter column reviews_read set default true;

alter table pull_request_window_facts
    add column review_decision text,
    add column review_decision_head text;

create table merge_window_code_owners (
    repo text primary key,
    base_sha text not null,
    path text not null,
    content text not null,
    unread text not null,
    read_at timestamptz not null
);

create table pull_request_window_files (
    repo text not null,
    number bigint not null,
    head_sha text not null,
    base_ref text not null,
    files text[] not null,
    unread text not null,
    read_at timestamptz not null,
    primary key (repo, number)
);
