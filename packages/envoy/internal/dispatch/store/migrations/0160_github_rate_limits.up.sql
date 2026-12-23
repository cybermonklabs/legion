-- 0160_github_rate_limits.up.sql
-- replaces: 0160_github_rate_limits.up.sql sha256:2dff40cbf1e2824bf4ad3b57d74a347c70ab084d510172020dbcee6832eb5c9c
-- The GitHub rate limits every Dispatch process obeys together. GitHub budgets the App
-- (its JWT calls) and each installation (its token's calls), not a process, and warns that requests
-- sent while limited may get the integration banned; while each process kept what GitHub answered
-- to itself, a limit one process met left the other asking GitHub until it met the limit too. Now
-- githubapp.Client reads the row of a request's scope before it sends the request, and refuses the
-- request while a limit is in force. Two requests go out anyway: the rate reading's ReadPastHold
-- read, which is sent past a REST call's primary limit of its installation but which a secondary
-- limit, or a limit of a kind no reader can tell, holds as it holds Read; and a request whose read
-- of the row failed. The client records the limit here when an answer is a rate limit
-- (githubapp/ratelimit).
--
-- One row per scope:
--   scope       which of GitHub's budgets the row's limit holds. githubapp.Limits
--               (githubapp/client.go) names the client's scopes, among them 'app' for the calls
--               the App JWT signs (installation lookups, token mints, the App webhook's delivery
--               endpoints) and 'installation:<id>' for the calls an installation's token makes.
--               Each webhook redelivery sweep keeps its own backoff under the scope
--               Sweeper.backoffScope names (redeliver/sweep.go), 'redelivery' for the App hook's
--               sweep, and checks it together with the App's scope (Sweeper.limitHeld), so a limit
--               met by redelivery requests doubles that sweep's wait and never the App's.
--   until       when a request under the scope may be sent again, judged against the database's
--               now(), as embeddings_rate_limit (0078) is: the one clock every process reads, so
--               they agree whatever their hosts' clocks say. A recorded limit never shortens one in
--               force (greatest of the two). Since 20261222194400 a GraphQL query waits instead
--               for shared_until, which a REST call's primary limit does not move
--               (ratelimit.Store.RecordRESTPrimary).
--   strikes     the limits struck under the scope (ratelimit.Store.Strike) since its count last
--               started again: the count starts again at one after ratelimit.StrikeReset with no
--               strike, and a redelivery sweep deletes its own row once a sweep finishes clear.
--               Each strike doubles the scope's least wait, from the floor to the ceiling that
--               ratelimit's strike statement sets; GitHub's own wait holds when it is longer. A
--               redelivery sweep strikes its own scope at each rate-limited answer (a dry run
--               only previews the strike). githubapp.Client strikes the scope of a GraphQL
--               query's token when the query meets a secondary limit: the installation's scope,
--               or the user's scope for a user access token. GitHub shares that limit between
--               the token's REST calls and its GraphQL queries (recordGraphQLLimit). Every other
--               limit is written by ratelimit.Store.Record, a secondary limit that a REST call
--               meets among them, or, for the primary limit a REST call meets, by
--               ratelimit.Store.RecordRESTPrimary (since 20261222194400); neither doubles its
--               wait.
--   updated_at  the database's now() at the last write. A sweep deletes only the row it read and
--               never a limit another process recorded after it (ratelimit.Store.Clear): since
--               20261222194400 it matches the row's revision, not updated_at, which two writes
--               can share.
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one
-- (`internal/dispatch/store/README.md`), each of its processes obeying
-- GitHub's answers on its own as before and its sweeps keeping their backoff in the NATS KV
-- bucket. Rolling back past it is an image rollback alone.
-- replaces: 0160_github_rate_limits.up.sql sha256:57d86343f9180d142c941be8f59a02528302c565daa27352a8fb04390081a485
-- replaces: 0160_github_rate_limits.up.sql sha256:adbb53b4faa178aa16cc58ee3559f537ce58ff9b4e702264348c19e6bee2dcc6
create table github_rate_limits (
    scope text primary key,
    until timestamptz not null,
    strikes integer not null default 0,
    updated_at timestamptz not null default now()
);
