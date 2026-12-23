-- 20261110030133_ci_reconcile_passes.up.sql
-- replaces: 20261110030133_ci_reconcile_passes.up.sql sha256:5460762c4b70b5d429d7866929886b8d2a9e525e36a3d4a183b25dff64e4b4e0
--
-- INFRA-1179: one row per CI reconcile pass, so the counts a pass reports outlive the container
-- log that carries its one INFO line. The log rotates fast -- the production pod's reached back
-- only 45 minutes -- and a person asking why a head has not settled needs the passes of the last
-- day, not of the last three quarters of an hour. The pass writes the row when it starts and
-- fills the rest in when it ends (internal/dispatch/cireconcile, Reconciler.beginPass and
-- Reconciler.endPass), and the pass that ends deletes every row older than 48 hours, so the
-- table holds about 576 rows of a deployment running one pass every five minutes.
--
--   id              the row's own identity, and the order two rows of one instant are read in.
--   instance        the server_processes row of the process that ran the pass
--                   (internal/dispatch/processes, Register). It carries no foreign key to that
--                   table on purpose: a process deletes its registry row when its HTTP drain
--                   ends, and these rows must outlive the process by a day, which a foreign key
--                   -- on delete cascade or restrict -- would make impossible either way.
--                   GET /api/v1/ci-reconcile/passes joins the two by this column to ask whether
--                   the process is still live. It reads a pass with no end time whose process
--                   has gone as one that ended without completing. A pass that recorded its end
--                   reads as its outcome, whatever became of its process.
--   started_at      when the pass started, written by the insert.
--   ended_at        when it ended, null while it is running and for a pass whose process died
--                   before it could write its end. The route tells those two apart by the
--                   process's own liveness, by the `ci-reconcile` lease and by whether the row
--                   is the newest one, never by the null alone.
--   outcome         how the pass ended, one of four values and no other, which the check below
--                   holds it to: 'complete', 'deadline' (its own five-minute bound cut it
--                   short), 'rate_limit' (a shared GitHub limit ended it where it stood) and
--                   'cancelled' (the process running it shut down, which cancelled the pass's
--                   context where it stood). A cancelled pass is told from a complete one
--                   because it did not read what it set out to read, and a reader of the row
--                   must not take it for a pass that finished. Null exactly while ended_at is
--                   null, which ci_reconcile_passes_ended_with_an_outcome holds the pair to.
--   the counts      as the release that created the table wrote them, the eight numbers the
--                   pass's one log line carried: the GraphQL queries it asked and the points
--                   GitHub charged them, the REST requests beside them and how many of those
--                   GitHub answered 304, the heads it had to read over REST, the CI records it
--                   changed, the heads it read whole and the heads it knew there were. The pass
--                   now fills four of them, the ones cireconcile's updatePass names and
--                   PassCounts describes, and leaves the other four null; no answer reads
--                   those. Each is null while the pass runs: a pass that has not ended has
--                   counted nothing yet, and a zero would read as a pass that found nothing to
--                   do.
--   the cursor      as the release that created the table wrote it, where the pass left the
--                   order for the pass after it, which was the address that pass took the
--                   order up at: the mapped repository, the number that named the page of its
--                   open pull requests -- one more than the last head of the page before it --
--                   and the first pull request of that page the pass did not finish, with
--                   cursor_rest saying the page was read from the repository's REST listing
--                   rather than from a query and cursor_counted that its heads were already
--                   among the heads the cycle knew the repository had. A pass that reached the
--                   end of the order left the zero cursor, which was the start of the order.
--                   The pass now leaves the cursor null (updatePass), and no answer reads it.
--                   GitHub's own opaque page token is not stored: it is valid only to the
--                   process that was handed it, and it says nothing to a person reading the
--                   row.
--
-- A new table nothing before this release names: the release before this one neither reads nor
-- writes it, so the two roll side by side
-- (`internal/dispatch/store/README.md`). The table starts empty; rolling back past it is an
-- image rollback alone.
-- The identifier is the UTC moment this file was created, as every migration past the numbered
-- series is named.
-- replaces: 20261110030133_ci_reconcile_passes.up.sql sha256:0303809d91d65fedc22c59dfa7769b99968ffe2ab70150e3e5310bbd7b54ad90
-- replaces: 20261110030133_ci_reconcile_passes.up.sql sha256:e09bf5e7bbda77fba6144566c25eedb3a85a90ab87459dc82c3aa50c3a0557e6
create table ci_reconcile_passes (
    id bigint generated always as identity primary key,
    instance uuid not null,
    started_at timestamptz not null default now(),
    ended_at timestamptz,
    outcome text check (outcome in ('complete', 'deadline', 'rate_limit', 'cancelled')),
    graphql_queries integer,
    graphql_points integer,
    rest_requests integer,
    rest_not_modified integer,
    heads_over_rest integer,
    records integer,
    heads integer,
    heads_known integer,
    cursor_repository text,
    cursor_from bigint,
    cursor_number bigint,
    cursor_rest boolean,
    cursor_counted boolean,
    constraint ci_reconcile_passes_ended_with_an_outcome check ((ended_at is null) = (outcome is null))
);

-- The one read the route makes: the passes of the last 24 hours, newest first. The prune's
-- delete of everything older than 48 hours reads the same order from the other end.
create index ci_reconcile_passes_started_at on ci_reconcile_passes (started_at desc, id desc);
