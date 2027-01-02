-- A request reads no sign-in token of a GitHub connection. The server uses the tokens on its own pool.
--
-- A request reads every column that stands here. A column that it has to read later needs a grant of its own.
-- This locks no table.
revoke select on public.github_connections from dispatch_app;
grant select (issuer, subject, state, github_user_id, github_login, access_expires_at, refresh_expires_at, connection_generation,
  token_generation, refresh_claimant, refresh_claim_until, updated_at) on public.github_connections to dispatch_app;
