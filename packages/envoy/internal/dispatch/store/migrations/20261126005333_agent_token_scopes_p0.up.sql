-- replaces: 20261126005333_agent_token_scopes_p0.up.sql sha256:b86ae89f3079ec6d4e892fb6fa65fd6c8f03fe41febecc527e36f4eb7d1763f0
-- replaces: 20261126005333_agent_token_scopes_p0.up.sql sha256:b080a74f44ca1ba556b876be323426163241940155a0fa73e64d4220d694f793
-- replaces: 20261126005333_agent_token_scopes_p0.up.sql sha256:9b6cd0a963af4be9f96818e2ddda638012674d4c227c30aed6e465e4fe699b73
alter table agent_tokens
    drop constraint agent_tokens_scopes_check,
    add constraint agent_tokens_scopes_check
        check (scopes <@ array['person','approve','p0'] and ('approve' <> all(scopes) or 'person' = any(scopes))) not valid;
