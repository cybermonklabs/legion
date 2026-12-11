-- 20261202060032_agent_token_expiry.up.sql — the moment each personal agent token stops working.
-- replaces: 20261202060032_agent_token_expiry.up.sql sha256:14f78c0ce6293b5875cfc0bb11380af087026903b3be1b3fbd26c6d27884742a
--
-- A personal token expires. A mint may name its expiry, at most 366 days after the
-- mint, and one that names none gets 90 days after it (api/agent_tokens.go). From expires_at on,
-- Dispatch refuses the token 401 TOKEN_EXPIRED, on both tables.
--
-- The default is in the column, and not left to the insert, for two reasons:
--
--   - Postgres evaluates a stable default such as now() once, at the `alter`, and stores the value
--     as the one every existing row reads. So each token that exists gets 90 days after this
--     migration ran, no agent stops at the deploy, and no row is rewritten.
--   - Dispatch rolls: the release before this one still serves against this schema while the new
--     one boots, and its mint names five columns (`insert into agent_tokens (owner, name,
--     token_hash, prefix, scopes)`). A column with no default would refuse that insert, and the
--     store's rule is that a migration must leave the release before it able to read and write
--     the schema (internal/dispatch/store/README.md). With the default, a token that release
--     mints during the rollout gets 90 days after its mint, as a mint of this release that names
--     no expiry does.
--
-- The release before this one reads no expires_at, so it serves a token past its expiry until
-- every process runs this release; that lasts as long as the rollout.
--
-- Adding a column whose default is stable writes the catalog alone, so each statement holds its
-- table's ACCESS EXCLUSIVE lock for milliseconds. The identifier is the UTC moment this was
-- written, as `migrationid` requires of every migration past the numbered series
-- (cmd/dispatch/README.md, "Database migrations").
alter table agent_tokens
  add column expires_at timestamptz not null default (now() + interval '90 days');
alter table agent_read_tokens
  add column expires_at timestamptz not null default (now() + interval '90 days');
