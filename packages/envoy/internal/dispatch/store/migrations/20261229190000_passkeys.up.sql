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
  used_at timestamptz,
  withdrawn boolean not null default false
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
  flags bigint not null check (flags between 0 and 255),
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

-- The read role reads every column but a link's token hash. It reads only what a migration grants
-- it by name.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (email, made_by, made_at, expires_at, used_at, withdrawn) on public.passkey_links to dispatch_reader;
    grant select (credential_id, email, user_handle, public_key, sign_count, aaguid, transports, flags, created_at, last_used_at)
      on public.passkeys to dispatch_reader;
    grant select (email, user_handle, signed_in_at, confirmed_at) on public.passkey_accounts to dispatch_reader;
    grant select (challenge_sha256, expires_at) on public.passkey_ceremonies to dispatch_reader;
  end if;
end
$$;
