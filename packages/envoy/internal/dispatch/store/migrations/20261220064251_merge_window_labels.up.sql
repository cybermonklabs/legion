-- The CI gate's facts and journal (DISPATCH_MERGE_WINDOW_CI_GATE): each pull request's labels as
-- the window's reconcile last read them, which the window compares with each verdict, and a row
-- for each write of the merge-window:held label.
--
--   pull_request_window_facts.labels   the label names GitHub answered at the last read of the
--                                      pull request, or after the window's own write of one;
--                                      null until a read has read them.
--   merge_window_label_writes          one row per write the window sent: the pull request, the
--                                      head it judged, add or remove, when it was written, and
--                                      its outcome: written, absent (a remove of a label the
--                                      pull request did not hold), failed (GitHub refused it,
--                                      or it was never sent) or unknown (it ended with no answer,
--                                      a server error or an unreadable answer, so it may have
--                                      landed). The last written, absent or unknown-add row of a
--                                      pull request tells whether the window's own add stands.
--
-- Rollout: a nullable column and a new table, which no released build reads.
alter table pull_request_window_facts add column labels text[];

create table merge_window_label_writes (
    id bigint generated always as identity primary key,
    repo text not null,
    -- GitHub PullRequest.number is a signed 32-bit GraphQL Int.
    -- https://docs.github.com/en/graphql/reference/other#int
    -- squawk-ignore prefer-bigint-over-int
    number integer not null check (number > 0),
    head text not null,
    action text not null check (action in ('add', 'remove')),
    written_at timestamptz not null default clock_timestamp(),
    outcome text not null check (outcome in ('written', 'absent', 'failed', 'unknown'))
);

create index merge_window_label_writes_pull on merge_window_label_writes (repo, number, id);
create index merge_window_label_writes_day on merge_window_label_writes (repo, written_at, id);
