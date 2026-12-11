-- 20261211035406_agent_token_scopes_issue_create.up.sql — readers accept issue-create before writers grant it.
--
-- The widening follows 20261126005333_agent_token_scopes_p0.up.sql: replace the named check in
-- one statement, admitting every old scope set and issue-create, alone or beside the others.
-- approve still requires person. The column default remains array['person','approve']; no row
-- is backfilled or rewritten, so no existing token gains authority. agent_read_tokens is unchanged.
-- The previous release reads token scope arrays without rejecting unknown words, so it can
-- serve beside this reader release while enforcement remains off.
--
-- Both subcommands are catalog-only: drop without cascade and add check not valid. No stored
-- row is scanned, and ACCESS EXCLUSIVE on agent_tokens lasts only for the catalog write under
-- the runner's lock_timeout and transaction-local statement_timeout. Squawk and those runner
-- timeouts guard this migration; the loader refuses census companions. The replaced check is
-- narrower, so existing rows satisfy the new check and no later validation is needed.
-- Widening agent_tokens_scopes_check in place in one catalog-only statement is safe because
-- previous readers ignore unknown scope words while enforcement stays off.
alter table agent_tokens
    -- squawk-ignore ban-drop-constraint
    drop constraint agent_tokens_scopes_check,
    add constraint agent_tokens_scopes_check
        check (scopes <@ array['person','approve','p0','issue-create'] and ('approve' <> all(scopes) or 'person' = any(scopes))) not valid;
