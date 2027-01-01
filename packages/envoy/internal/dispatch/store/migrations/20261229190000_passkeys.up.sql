-- Single-use enrollment links, WebAuthn credentials and the challenges a finish has already used,
-- and a person's passkey sign-in in their people row: its stable user handle, when it last signed
-- in and when its invitation was last confirmed. Those three columns stand beside Google's refresh
-- token and confirmation in people, so either sign-in path keeps the other's state. A person has one
-- people row, and an enrollment's transaction makes it (access.PrepareInvitedMember) before it
-- records the handle. The three tables have no foreign key to people: passkeys and links name an
-- email as Google's people columns do, and a link names a person before they have a row.
-- These tables and columns hold identity, not project content, and refer to no project.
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

create table passkey_ceremonies (
  challenge_sha256 bytea primary key check (octet_length(challenge_sha256) = 32),
  expires_at timestamptz not null
);

create index passkey_ceremonies_expires_at on passkey_ceremonies (expires_at);

alter table people
  add column passkey_handle bytea,
  add column passkey_signed_in_at timestamptz,
  add column passkey_confirmed_at timestamptz;

-- Every row holds null in the new columns, which both checks accept, so the checks need not read
-- the rows; 20261229190001_passkeys_validated validates them.
alter table people add constraint people_passkey_handle_check
  check (octet_length(passkey_handle) = 16) not valid;
alter table people add constraint people_passkey_signin_check
  check (passkey_handle is not null or (passkey_signed_in_at is null and passkey_confirmed_at is null)) not valid;

-- people holds a row for each person who signed in, a few hundred, and the new column is null in
-- each of them, so the build holds the table's writes for an instant.
-- squawk-ignore require-concurrent-index-creation
create unique index people_passkey_handle on people (passkey_handle);

-- The read role reads every column but a link's token hash. It reads only what a migration grants
-- it by name.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (email, made_by, made_at, expires_at, used_at, withdrawn) on public.passkey_links to dispatch_reader;
    grant select (credential_id, email, user_handle, public_key, sign_count, aaguid, transports, flags, created_at, last_used_at)
      on public.passkeys to dispatch_reader;
    grant select (passkey_handle, passkey_signed_in_at, passkey_confirmed_at) on public.people to dispatch_reader;
    grant select (challenge_sha256, expires_at) on public.passkey_ceremonies to dispatch_reader;
  end if;
end
$$;
