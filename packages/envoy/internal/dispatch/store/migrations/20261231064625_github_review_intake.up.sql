-- Keep signed GitHub review bodies apart from issue events and their publications.
create table github_review_intake (
    repository_id bigint not null,
    pull_id bigint not null,
    review_id bigint not null,
    repo text not null,
    number bigint not null,
    review jsonb not null,
    event_id bigint unique references events(id) on delete cascade,
    primary key (repository_id, pull_id, review_id)
);

create index github_review_intake_pending on github_review_intake (repo, number)
    where event_id is null;
