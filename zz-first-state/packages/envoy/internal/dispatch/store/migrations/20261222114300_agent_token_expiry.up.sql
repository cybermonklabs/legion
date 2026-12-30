-- replaces: 20261222114300_agent_token_expiry.up.sql sha256:68d6c9261cd0c7070ac8be9d385551de4ea545e6740d82d7a91b8bd1f9317a26
alter table agent_tokens
  add column expires_at timestamptz not null default (now() + interval '90 days');
alter table agent_read_tokens
  add column expires_at timestamptz not null default (now() + interval '90 days');
