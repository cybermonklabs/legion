-- 20261130021129_pull_request_heads_ci_read.up.sql
-- replaces: 20261130021129_pull_request_heads_ci_read.up.sql sha256:1dd0a3e47bcbdb3a58a7caddd4dd8fbaaf473dfeb4204d1b03cceb3f442e46d2
--
-- Gives each pull request's head row the head commit Dispatch's CI reconcile last took up, so the
-- reconcile reads CI only for the heads an event left unread rather than listing every open pull
-- request of every repository it covers at every pass (cireconcile.Reconciler.Pass).
--
--   ci_read_sha   the head_sha a pass took up: it asked the CI bucket whether the listener holds
--                 the head's record, stamped the head where it does, and read the head from GitHub
--                 and recorded it where it does not. Every write of a row's head moves head_sha and
--                 leaves this column as it was (delivery.UpsertPullRequestHead), so a head an event
--                 moved is unread for CI again with no writer having to say so. Null on every row
--                 this migration finds, so the first passes take up every open head once, at most
--                 cireconcile.UnreadPerPass (500) a pass, and read each from GitHub: no CI record
--                 written before this release carries the webhook mark (cistore.State.Webhook).
--
-- pull_request_heads_ci_unread holds exactly the rows a pass reads (cireconcile's unreadHeadsQuery):
-- the open rows whose head no pass has stamped, ordered by the event that moved them. A row
-- leaves it when a pass stamps it or its pull request closes or merges. A pass stamps a head once
-- a webhook has marked its record, or when it gives the head up, so the index holds the open heads
-- an event moved since the last pass and, for as long as each stays open at that commit, every
-- open fork head, every open head whose record no webhook has marked, and every open head whose
-- read found no check run. It holds no closed or merged pull request's row.
--
-- An added nullable column and an index: the release before this one neither reads nor writes the
-- column and serves beside this one unchanged
-- (`internal/dispatch/store/`internal/dispatch/store/README.md`). The column takes no default, so
-- the alter writes no row; the index is built in the runner's one transaction over the open rows
-- alone. The census answers 0: the migration refuses no row.
--
-- The partial index keys `(event_at, repo, number)` and its predicate is
-- `state = 'open' and ci_read_sha is distinct from head_sha`. `cireconcile.unreadHeadsQuery`
-- also filters empty SHAs, event grace and pending retries; beside an older listener a pass can
-- revisit stamped heads through `openHeadsQuery`. Stamping a head a webhook already recorded
-- requires no GitHub call. Index creation takes `SHARE`, but the transaction still holds the
-- ALTER's `ACCESS EXCLUSIVE` until commit.
alter table pull_request_heads add column ci_read_sha text;

create index pull_request_heads_ci_unread on pull_request_heads (event_at, repo, number)
    where state = 'open' and ci_read_sha is distinct from head_sha;
