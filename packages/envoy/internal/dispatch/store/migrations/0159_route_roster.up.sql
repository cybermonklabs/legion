-- 0159_route_roster.up.sql
-- replaces: 0159_route_roster.up.sql sha256:fc0bb9500c19f9c914c13c79edfe1d152c09d576cf1a228f0b5e2659a9f8066d
-- The listener's last answer to GET /v1/sessions, which every issue read judges its
-- route_status against and GET /api/v1/agents lists (api/issue_route_status.go). Each process
-- used to keep its own copy, so two processes asked the listener moments apart and could read one
-- route live on one and no_holder on the other, and a filtered page cut on one held other issues
-- than the next page cut on the other.
-- One stored answer serves every process: a read judges against this row while it is fresh, and a
-- process that finds it stale or missing asks the listener once (its own single-flight fetch) and
-- stores the answer here, where the other process reads it.
--
-- One singleton row (id enforced true by the check, so a second insert never succeeds), as
-- embeddings_rate_limit (0078) is:
--   answered    false when the listener failed or did not answer: every route then reads unknown
--               and the agents list answers 503 on every process until expires_at, rather than
--               each process waiting out the listener's silence of its own.
--   sessions    the sessions as the listener listed them, live and unresponsive alike
--               (envoy.Client.Sessions asks with include=unresponsive), each an envoy.Session
--               (envoy/client.go) with its state; '[]' when not answered.
--   sent_at     when the call that got this answer was sent, by the database's clock. An answer
--               is stored only over an older one (`where route_roster.sent_at < excluded.sent_at`),
--               so a slow call that answers after a later one never replaces the newer answer.
--   expires_at  until when the row serves reads, judged against the database's now(): sent_at
--               plus the answer's TTL, or, for a failure, the moment it was known plus the silence.
--               The database's clock is the one both processes read, so they agree on freshness
--               whatever their hosts' clocks say.
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one
-- (`internal/dispatch/store/README.md`), keeping its per-process copy
-- while this release reads the shared row, so while both serve only processes of this release
-- agree on a route and on the agents list. Rolling back past it is an
-- image rollback alone.
-- replaces: 0159_route_roster.up.sql sha256:fe220ed46c2d5627651c7498e32f39b81c976de7d9650190a5bc448f242c455f
-- replaces: 0159_route_roster.up.sql sha256:e8cd5e5d14897a6be268995ada57b49e13cd0609a8bcd507f0ad9893a82158b5
create table route_roster (
    id boolean primary key default true check (id),
    answered boolean not null,
    sessions jsonb not null,
    sent_at timestamptz not null,
    expires_at timestamptz not null
);
