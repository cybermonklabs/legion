-- Explicit grants are separate from scopes arrays: an earlier build reads and rewrites those
-- arrays without knowing this scope. Its rewrite must neither drop this grant nor replace it
-- with person. No default, fill or trigger creates a grant.
--
-- A grant belongs either to a person, keyed by Dispatch's canonical login, or to a token that
-- may write. The foreign key excludes read-only tokens and removes a deleted token's grants.
-- People need not have signed in yet when deployment configuration seeds the owner's grant,
-- so person deliberately has no foreign key to people.
--
-- granted_by records the canonical login that delegated a token grant, or the literal
-- deployment-configuration for the boot's seed. An additive table leaves every earlier reader
-- and writer unchanged. No existing table's scopes constraint or default changes.
create table explicit_scope_grants (
  person text check (person <> '' and person = lower(btrim(person))),
  token_id uuid references agent_tokens(id) on delete cascade,
  scope text not null check (scope = 'force-start'),
  granted_by text not null check (granted_by <> ''),
  granted_at timestamptz not null default now(),
  check ((person is not null) <> (token_id is not null))
);
create unique index explicit_scope_grants_person on explicit_scope_grants (person, scope) where person is not null;
create unique index explicit_scope_grants_token on explicit_scope_grants (token_id, scope) where token_id is not null;
