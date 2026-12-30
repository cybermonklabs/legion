-- replaces: 20261120023712_agent_read_tokens.up.sql sha256:be9b30743b4f161a2f4764281cb5a657db56db3e1d6f6fd386dc2f8338ee0a3f
-- replaces: 20261120023712_agent_read_tokens.up.sql sha256:adeb88924474386040b57bdfa38f8c84af1dc0f181a3b4cbf7b520f3aef2c014
-- replaces: 20261120023712_agent_read_tokens.up.sql sha256:d13b031709b899e63fd6be0782873d290b4c6163981a260d633229847a27228b
-- replaces: 20261120023712_agent_read_tokens.up.sql sha256:874013a832313137313b34a62692f38a50ad80dddd906e96568a088a428ca785
create table agent_read_tokens (
  id uuid primary key default gen_random_uuid(),
  owner text not null,
  name text not null,
  token_hash bytea not null unique,
  prefix text not null,
  scopes text[] not null
    check (scopes <@ array['read','person'] and 'read' = any(scopes)),
  created_at timestamptz not null default now(),
  last_used_at timestamptz,
  revoked_at timestamptz
);
create index agent_read_tokens_owner_created_at on agent_read_tokens (owner, created_at desc);
