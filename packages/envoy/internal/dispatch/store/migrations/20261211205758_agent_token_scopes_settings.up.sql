-- Widen the personal-token scope check without scanning existing rows. Read-only tokens remain in
-- agent_read_tokens, whose narrower check is unchanged. No existing token gains the new scope.
alter table agent_tokens
    drop constraint agent_tokens_scopes_check,
    add constraint agent_tokens_scopes_check
        check (scopes <@ array['person','approve','p0','settings'] and ('approve' <> all(scopes) or 'person' = any(scopes))) not valid;
