-- replaces: 20261110030133_ci_reconcile_passes.up.sql sha256:5460762c4b70b5d429d7866929886b8d2a9e525e36a3d4a183b25dff64e4b4e0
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
