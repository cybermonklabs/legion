-- Repository identity evidence is separate from grants and current-name state so replayed or late deliveries cannot restore either.
create table public.github_repository_observations (
  source text not null,
  source_key text not null check (source_key <> ''),
  repository_id bigint not null check (repository_id > 0),
  repository text not null default '',
  previous_repository text not null default '',
  queried_repository text not null default '',
  action text not null default '',
  visibility text not null default '',
  observed_at timestamptz not null,
  last_observed_at timestamptz not null,
  recorded_at timestamptz not null default clock_timestamp(),
  primary key (source, source_key),
  constraint github_repository_observations_source_check
    check (source in ('github_delivery', 'repository_authority_rest')),
  constraint github_repository_observations_observation_shape check (
    (source = 'github_delivery' and repository <> '' and previous_repository <> ''
      and queried_repository = '' and action in ('renamed', 'transferred') and visibility = '')
    or
    (source = 'repository_authority_rest' and repository = '' and previous_repository = ''
      and queried_repository <> '' and action = '')
  ),
  constraint github_repository_observations_observation_times
    check (last_observed_at >= observed_at)
);
create index github_repository_observations_repository_id on public.github_repository_observations (repository_id);

create table public.github_repository_identity_cursor (
  singleton boolean primary key default true check (singleton),
  cycle bigint not null default 0 check (cycle >= 0),
  after_repository text not null default ''
);
insert into public.github_repository_identity_cursor (singleton) values (true);
revoke all on public.github_repository_observations, public.github_repository_identity_cursor from public, dispatch_app, dispatch_row_limited;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (action, last_observed_at, observed_at, previous_repository, queried_repository, recorded_at,
      repository, repository_id, source, source_key, visibility)
      on public.github_repository_observations to dispatch_reader;
    grant select (after_repository, cycle, singleton) on public.github_repository_identity_cursor to dispatch_reader;
  end if;
end
$$;
