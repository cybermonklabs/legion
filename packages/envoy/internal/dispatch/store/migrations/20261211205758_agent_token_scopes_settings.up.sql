-- 20261211205758_agent_token_scopes_settings.up.sql — a personal token may hold settings.
--
-- The widening follows 20261211035406_agent_token_scopes_issue_create.up.sql: replace the named
-- check in one statement, admitting every old scope set and settings, alone or beside the others.
-- approve still requires person. The column default remains array['person','approve']; no row
-- is backfilled or rewritten, so no existing token gains the new scope. agent_read_tokens, whose
-- narrower check keeps a read-only token from holding settings, is unchanged.
--
-- Both subcommands are catalog-only: drop without cascade and add check not valid. No stored
-- row is scanned, and ACCESS EXCLUSIVE on agent_tokens lasts only for the catalog write under
-- the runner's lock_timeout and transaction-local statement_timeout. The replaced check is
-- narrower, so existing rows satisfy the new check and no later validation is needed.
alter table agent_tokens
    -- squawk-ignore ban-drop-constraint
    drop constraint agent_tokens_scopes_check,
    add constraint agent_tokens_scopes_check
        check (scopes <@ array['person','approve','p0','settings','issue-create'] and ('approve' <> all(scopes) or 'person' = any(scopes))) not valid;
