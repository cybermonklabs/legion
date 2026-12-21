-- Dispatch estimates GitHub's GraphQL processing time by how long each request takes to answer.
-- Dispatch applies the shared budget per App (ratelimit.Store.TakeGraphQLTime). A
-- query is recorded when it is sent, with took null while it is in flight, and counted then at the
-- most one query can take (GraphQLQueryMost), so a query in flight holds the other readers back at
-- least as much as it can take; its own time fills took once GitHub answers (SettleGraphQLTime). A
-- waiting reader keeps its place by id until admission, cancellation or expiry (waiting_until).
-- Only sent queries count toward the budget. A take deletes expired waiters and old sent queries.
create table github_graphql_time (
    id bigint generated always as identity primary key,
    scope text not null,
    sent_at timestamptz not null,
    took interval,
    waiting_until timestamptz,
    constraint github_graphql_time_waiting_unsettled check (waiting_until is null or took is null)
);

create index github_graphql_time_scope_sent_at on github_graphql_time (scope, sent_at) where waiting_until is null;
create index github_graphql_time_scope_waiting on github_graphql_time (scope, id) where waiting_until is not null;

-- A new table, created empty; no existing row is read or rewritten. The release before this one
-- neither reads nor writes it, so it rolls beside this one (internal/dispatch/store/README.md,
-- "Rolling releases"): an old pod paces its queries by its own share and records none here, so
-- while both run the new pods see less of the App's GraphQL time than GitHub does. Rolling back
-- needs only the image.
