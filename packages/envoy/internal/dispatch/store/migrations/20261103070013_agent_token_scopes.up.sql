-- replaces: 20261103070013_agent_token_scopes.up.sql sha256:9208d8b8df4ea2f0ff0320ea694d910e2e32eaf1bb05c479dbed8a6ac91bde10
-- replaces: 20261103070013_agent_token_scopes.up.sql sha256:97c6c46b04f84a2be5fab034c9a9ee927903cb04e1548cb7f0eb635555800d8d
alter table agent_tokens
  add column scopes text[] not null default array['person','approve']
  check (scopes <@ array['person','approve']
         and ('approve' <> all(scopes) or 'person' = any(scopes)));
