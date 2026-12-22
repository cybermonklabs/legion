-- 20261101030538_embedder_active.up.sql
-- replaces: 20261101030538_embedder_active.up.sql sha256:4219a4e8b132d2f94610d51ad205a2868885d86deb1a02e8d4b1fbe2ca2d4949
-- The one embedder identity (embed.Embedder.Identity) the embedding queue of every server process
-- works for, so that two builds, or two processes, configured with different embedders do not
-- each drop the vectors the other makes (internal/dispatch/embedqueue, active.go).
--
-- The identity stays active while any live server_processes row (migration 0135, embedder_identity
-- from 20261101030537) carries it. When none does, the identity of the earliest-started live
-- process that carries one becomes active, by a compare-and-set on this row; with no such
-- process, the process that looks records its own, and with no row yet, the first process to look
-- records its own. A process whose identity is not active embeds no queue row, reserves no tokens
-- and skips the coverage pass's identity steps, which drop each vector another identity made and
-- re-admit each row dead under another identity (embedqueue.Cover). The rest of its pass still
-- runs: it settles each dead row whose text has nothing to embed, with no vector, adds the missing
-- issue rows and repairs the stale ones, which makes a dead one alive. since is when the identity
-- became active.
--
-- One row at most: one is the primary key and can only be true.
--
-- A new table: the release before this one neither reads nor writes it, which is what a rolling
-- update requires of a migration (`internal/dispatch/store/README.md`).
--
-- Nothing existing is read, locked or rewritten.
-- replaces: 20261101030538_embedder_active.up.sql sha256:187881a860bf474372aa4fa19f031b249309729f9932f8faefbb173dd3c805a2
-- replaces: 20261101030538_embedder_active.up.sql sha256:d0df7dab3764e1543f3097ea17ac19107fefb7c2d293355fbbc2f3118d9f8df1
create table embedder_active (
  one boolean primary key default true check (one),
  identity text not null,
  since timestamptz not null default now()
);
