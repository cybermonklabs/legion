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
alter table public.github_repository_observations enable row level security;
create policy dispatch_row_security on public.github_repository_observations to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.github_repository_observations using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on public.github_repository_observations from dispatch_app;

create table public.github_repository_identity_cursor (
  singleton boolean primary key default true check (singleton),
  cycle bigint not null default 0 check (cycle >= 0),
  after_repository text not null default ''
);
insert into public.github_repository_identity_cursor (singleton) values (true);
alter table public.github_repository_identity_cursor enable row level security;
create policy dispatch_row_security on public.github_repository_identity_cursor to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.github_repository_identity_cursor using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on public.github_repository_identity_cursor from dispatch_app;
