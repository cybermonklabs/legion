-- 20261220005643_ci_commit_statuses.up.sql
--
-- Dispatch's CI record of commit statuses (INFRA-3663, plan plan-ci-from-events v12.5, W2-E3, D17).
-- Only the CI-lane intake writes it (internal/dispatch/cievents), from the status deliveries of the
-- listener's App webhook it publishes on the CI lane and the repair and backfill answers Dispatch
-- publishes there.
--
-- ci_commit_statuses: the newest status of each context at a commit, in any state, pending included,
--   one row per (lower(repo), head_sha, context).
--   repo, repository_id, head_sha   as in ci_check_runs.
--   context              the status context.
--   status_id            GitHub's id of the status held; null on a marker row of a context with no
--                        status held yet, and on a repair answer's status (which carries no numeric id)
--                        until a delivery of its created_at fills it.
--   state, created_at    the status held: GitHub's state and created_at. Both are null only on a
--                        marker row of a context with no status held yet.
--   target_url, description
--                        the status's fields.
--   creator_login, creator_id
--                        the status's creator: a delivery's sender, a marker read's GraphQL creator, or
--                        the commit's status list's creator; both null for an unknown creator. A newer
--                        status replaces the whole row, its creator included.
--   body_omitted         the lane carried a delivery of the context as a marker, its body left out, and
--                        no repair answer since has read the context.
--   read_at, read_status, read_phase, first_stored_at, last_delivery_at, last_message_at,
--   stream_seq, stream_epoch, delivery
--                        as in ci_check_runs; the stream position is where the status held was last
--                        observed.
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one neither
-- reads nor writes it, so it rolls beside this one (cmd/dispatch/README.md, "Database migrations").
-- Rolling back past it is an image rollback alone: an earlier build ignores it.
create table ci_commit_statuses (
    repo text not null,
    repository_id bigint not null,
    head_sha text not null,
    context text not null,
    status_id bigint,
    state text,
    created_at timestamptz,
    target_url text not null default '',
    description text not null default '',
    creator_login text,
    creator_id bigint,
    body_omitted boolean not null default false,
    read_at timestamptz,
    -- read_status holds an HTTP status, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    read_status integer,
    read_phase text,
    first_stored_at timestamptz not null,
    last_delivery_at timestamptz,
    last_message_at timestamptz not null,
    stream_seq bigint not null,
    stream_epoch bigint not null,
    delivery text not null,
    constraint ci_commit_statuses_held_status check (
        (state is null) = (created_at is null) and (state is not null or body_omitted)
    )
);

-- ci_commit_status_by_creator: the newest status of each known creator of a context at a commit, one
--   row per (lower(repo), head_sha, context, creator_id), written in the same transaction as the
--   context's ci_commit_statuses row from deliveries, repair answers and the backfill's status list
--   (plan D17, INFRA-4843 R29's verification repair, which must see an older status of one bot that
--   another account's newer status hides). An unknown creator writes no row here. ci_commit_statuses
--   and its readers keep the context's newest status, creator included.
--   repo, head_sha, context, creator_id, creator_login
--                        the context and its creator.
--   status_id, state, created_at, target_url, description
--                        that creator's newest status of the context, ordered as the context's
--                        (cievidence.CompareStatus); status_id null for a repair answer's status
--                        until a delivery of its created_at fills it.
--   stream_seq, stream_epoch, delivery
--                        where that status was last observed, and the claim of its message.
create table ci_commit_status_by_creator (
    repo text not null,
    head_sha text not null,
    context text not null,
    creator_id bigint not null,
    creator_login text not null,
    status_id bigint,
    state text not null,
    created_at timestamptz not null,
    target_url text not null default '',
    description text not null default '',
    stream_seq bigint not null,
    stream_epoch bigint not null,
    delivery text not null
);

create unique index ci_commit_status_by_creator_key on ci_commit_status_by_creator (lower(repo), head_sha, context, creator_id);

create unique index ci_commit_statuses_context on ci_commit_statuses (lower(repo), head_sha, context);
