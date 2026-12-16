-- One installation token per installation, shared by every replica so that all of them send the
-- same Authorization text, which is what a validator answers to. Sealed: a copy of the database
-- alone holds no token.
create table gateway.installation_tokens (
  installation_id bigint primary key,
  generation bigint not null,
  sealed bytea not null,
  expires_at timestamptz not null,
  permissions jsonb not null,
  minted_at timestamptz not null default now());

-- Unlogged: a crash loses only an hour of savings, since a validator dies with its token's
-- generation within the hour. Generation 0 holds validators that cross tokens.
create unlogged table gateway.validators (
  installation_id bigint not null,
  generation bigint not null,
  key bytea not null,
  etag text,
  last_modified text,
  status smallint not null,
  header bytea not null,
  accepted text,
  repository text,
  body bytea not null,
  stored_at timestamptz not null default now(),
  used_at timestamptz not null default now(),
  primary key (installation_id, generation, key));
create index validators_lasting_used on gateway.validators (used_at) where generation = 0;

create table gateway.repositories (
  repository_id bigint primary key,
  full_name text not null,
  read_at timestamptz not null default now());
