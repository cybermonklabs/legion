-- Single-use enrollment links, WebAuthn credentials, their stable user handles and the
-- challenges a finish has already used. Passkey confirmation is separate from Google's
-- refresh token and confirmation in people, so either sign-in path keeps the other's state.
-- No foreign key to people: its own guards refuse removing recorded accounts and truncating
-- the table; a referring table would refuse the truncate before that guard explains why.
-- These tables hold identity, not project content, and refer to no project.
create table passkey_links (
  token_sha256 bytea primary key check (octet_length(token_sha256) = 32),
  email text not null check (email <> '' and email = lower(btrim(email))),
  made_by text not null check (made_by <> ''),
  made_at timestamptz not null default now(),
  expires_at timestamptz not null check (expires_at > made_at),
  used_at timestamptz
);

create index passkey_links_email on passkey_links (email) where used_at is null;

create table passkeys (
  credential_id bytea primary key check (octet_length(credential_id) between 1 and 1023),
  email text not null check (email <> '' and email = lower(btrim(email))),
  user_handle bytea not null check (octet_length(user_handle) between 1 and 64),
  public_key bytea not null check (octet_length(public_key) > 0),
  sign_count bigint not null default 0 check (sign_count between 0 and 4294967295),
  aaguid bytea not null check (octet_length(aaguid) in (0, 16)),
  transports text[] not null default '{}',
  flags smallint not null check (flags between 0 and 255),
  created_at timestamptz not null default now(),
  last_used_at timestamptz
);

create index passkeys_email on passkeys (email);

create table passkey_accounts (
  email text primary key check (email <> '' and email = lower(btrim(email))),
  user_handle bytea not null unique check (octet_length(user_handle) = 16),
  signed_in_at timestamptz,
  confirmed_at timestamptz
);

create table passkey_ceremonies (
  challenge_sha256 bytea primary key check (octet_length(challenge_sha256) = 32),
  expires_at timestamptz not null
);

create index passkey_ceremonies_expires_at on passkey_ceremonies (expires_at);

-- Only the system pool reads links, accounts or used challenges. Request-pool member and
-- access reads count credentials, so passkeys keeps the role's default table privileges.
revoke all on passkey_links, passkey_accounts, passkey_ceremonies from dispatch_app;
