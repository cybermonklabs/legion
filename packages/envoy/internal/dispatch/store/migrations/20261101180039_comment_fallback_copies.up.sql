-- replaces: 20261101180039_comment_fallback_copies.up.sql sha256:7f237db6023c46f0645bfbec82e6977d1a6f406a678e9ad558ef178d69a5f4fa
-- replaces: 20261101180039_comment_fallback_copies.up.sql sha256:753a4ed752e84068abcfe99c2237745dafbc255c17e6f822a78b76e01bdd45a9
-- replaces: 20261101180039_comment_fallback_copies.up.sql sha256:dc726f55c1ed36cd5afbd45b2d54836ab3fa642d24e0195977c932252e75295c
-- The earlier release has no fallback pass, and its outbox skips events already published. A row
-- left for that release to serve alone is never sent. Before rolling back past
-- `20261101180039_comment_fallback_copies`, run `select count(*) from comment_fallback_copies where
-- settled_at is null` and roll back only when it answers `0`, or let the fallback pass drain the
-- rows first.
create table comment_fallback_copies (
    comment_id uuid not null,
    destination text not null,
    event_id bigint not null,
    session_id text,
    target text,
    created_at timestamptz not null default now(),
    next_attempt_at timestamptz,
    attempt_count integer not null default 0,
    settled_at timestamptz,
    published boolean not null default false,
    primary key (comment_id, destination),
    check ((session_id is null) <> (target is null))
);

create index comment_fallback_copies_unsettled on comment_fallback_copies (created_at) where settled_at is null;
