-- Each GraphQL query a Dispatch process sends under an App, with the time GitHub took to answer
-- it: the shared budget of GitHub's secondary limit on GraphQL processing time, which GitHub counts
-- for the whole App and Dispatch estimates by response time (ratelimit.Store.TakeGraphQLTime). A
-- query is recorded when it is sent, at the most one query can take (GraphQLQueryMost), and its own
-- time replaces that once GitHub answers (SettleGraphQLTime), so a query in flight holds the other
-- readers back at least as much as it can take. Rows older than the trailing minute are deleted by
-- the next query's take.
create table github_graphql_time (
    id bigint generated always as identity primary key,
    scope text not null,
    sent_at timestamptz not null,
    took interval not null
);

create index github_graphql_time_scope_sent_at on github_graphql_time (scope, sent_at);

-- A new table, created empty; no existing row is read or rewritten. The release before this one
-- neither reads nor writes it, so it rolls beside this one (internal/dispatch/store/README.md,
-- "Rolling releases"): an old pod paces its queries by its own share and records none here, so
-- while both run the new pods see less of the App's GraphQL time than GitHub does. Rolling back
-- needs only the image.
