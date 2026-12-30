-- replaces: 0063_oauth_refresh_tokens_redeemable.up.sql sha256:a499b256c945f6414b8c4beb1d68945f1a515cb369639d45aa1aeed469296201
-- replaces: 0063_oauth_refresh_tokens_redeemable.up.sql sha256:74df76df86107a1bcd18058b893138a18ea302fc10f2f067832179568d193829
-- squawk-ignore require-concurrent-index-deletion
drop index if exists oauth_refresh_tokens_request;
--
-- Build the index itself rather than keeping a prebuilt one: a failed CREATE INDEX CONCURRENTLY
-- can leave an INVALID index, and an index of the name built another way can have other keys.
-- Neither can replace the dropped request_id index.
-- squawk-ignore require-concurrent-index-deletion
drop index if exists oauth_refresh_tokens_redeemable;
--
-- The runner applies this migration in a transaction, where CONCURRENTLY is refused, so the drops
-- and the build commit together (0056_grants_live_expiry.up.sql and
-- 0057_grants_request_and_live_expiry.up.sql build in a transaction too). A non-transactional
-- migration holds exactly one concurrent index statement, so it cannot drop and build together.
-- squawk-ignore require-concurrent-index-creation
create index oauth_refresh_tokens_redeemable on oauth_refresh_tokens (request_id, active, coalesce(grace_until, 'infinity'::timestamptz));
