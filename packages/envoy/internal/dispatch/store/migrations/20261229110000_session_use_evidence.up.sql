set local lock_timeout = '500ms';
lock table public.agent_sessions,
  public.project_privacy_preparations,
  public.session_history_complete
  in access exclusive mode nowait;

alter table public.agent_sessions
  add column session_use_times jsonb,
  add column session_person_times jsonb,
  add column session_use_activation text,
  add column session_projects_unknown boolean,
  add column broker_history text,
  add column broker_principals text[],
  add column broker_use_placement boolean,
  add column broker_sealed boolean,
  add column ever_registered boolean,
  add column transcript_sources jsonb,
  add column transcript_sources_at timestamptz,
  add column transcript_registration text,
  add column transcript_registered_at timestamptz,
  add column restore_closed boolean;

alter table public.session_history_complete
  add column old_projects_account_only boolean not null default false;

create table public.session_use_state (
  singleton boolean primary key default true check (singleton),
  broker bigint not null default 0,
  own_any bigint not null default 0,
  broker_own bigint not null default 0,
  restore_revision bigint not null default 0,
  restored_at timestamptz,
  restore_projects text[],
  takeover_end timestamptz,
  takeover_activation text,
  observed_broker bigint not null default 0,
  broker_configured boolean
);
insert into public.session_use_state default values;

create table public.session_use_broker_records (
  number bigint primary key,
  session_id text not null,
  kind text not null,
  use_number bigint,
  payload jsonb not null,
  ingested_at timestamptz not null default clock_timestamp(),
  preissue_activation text
);
create index session_use_broker_session on public.session_use_broker_records(session_id, number);
create index session_use_broker_attestation on public.session_use_broker_records(use_number, number) where use_number is not null;

create table public.session_use_own_records (
  number bigint primary key,
  session_id text not null,
  session_sha256 text not null,
  broker_retained boolean not null default false,
  broker_required boolean not null,
  use jsonb not null,
  identity_sha256 text not null,
  recorded_at timestamptz not null default clock_timestamp()
);
create index session_use_own_session on public.session_use_own_records(session_id, number);
create index session_use_own_hash on public.session_use_own_records(session_sha256, number);
create index session_use_own_identity on public.session_use_own_records(identity_sha256, number);
create index session_use_own_pending on public.session_use_own_records(number) where broker_required and not broker_retained;

create table public.session_use_floor_losses (
  number bigint primary key,
  session_sha256 text not null,
  project_keys text[] not null,
  restore_revision bigint not null,
  observed_at timestamptz not null,
  requested boolean not null default false,
  resolution text check (resolution in ('replayed', 'closed')),
  closure_number bigint
);
create index session_use_floor_pending on public.session_use_floor_losses(number) where resolution is null;
create index session_use_floor_session on public.session_use_floor_losses(session_sha256, number);

create table public.session_use_closures (
  session_sha256 text primary key,
  session_id text,
  project_keys text[] not null,
  closed_at timestamptz not null default clock_timestamp(),
  broker_retained boolean not null default false,
  own_number bigint
);

create table public.session_use_sessions (
  session_id text collate "C" primary key,
  session_sha256 text not null,
  broker_sealed boolean not null default false,
  ever_registered boolean not null default false,
  transcript_sources jsonb,
  transcript_registration text,
  transcript_registered_at bigint,
  transcript_sources_at bigint,
  origin_unknown boolean not null default false,
  historical_projects_unknown boolean not null default false,
  historical_person_unknown boolean not null default false,
  historical_project_keys text[] not null default '{}',
  source_sessions text[] not null default '{}'
);
create index session_use_sessions_unsealed on public.session_use_sessions(session_id) where not broker_sealed;
create index session_use_sessions_hash on public.session_use_sessions(session_sha256, session_id);

create table public.session_use_historical_accounts (
  principal_sha256 text primary key,
  principal text not null,
  known boolean not null,
  project_keys text[] not null
);

create table public.session_use_census (
  singleton boolean primary key default true check(singleton),
  source_index integer not null default 0,
  after_key jsonb,
  activation text,
  completed_activation text,
  completed_at timestamptz,
  generation bigint not null default 0
);
insert into public.session_use_census default values;

create table public.session_use_restore_jobs (
  restore_id text primary key,
  restore text not null,
  input jsonb not null,
  broker_required boolean not null,
  project_keys text[] not null,
  every_project text[] not null,
  seals_through bigint not null,
  after_session text collate "C" not null default '',
  through_session text collate "C" not null,
  done boolean not null default false,
  started_at timestamptz not null default clock_timestamp()
);

create table public.session_use_work (
  project_key text not null,
  revision bigint not null,
  source_table text not null,
  started_at timestamptz not null default clock_timestamp(),
  after_key jsonb,
  done_at timestamptz,
  primary key (project_key, revision, source_table),
  foreign key (project_key, revision) references public.project_privacy_preparations(project_key, revision) on delete cascade
);

create table public.session_use_waiting (
  session_id text collate "C" not null,
  source_table text not null,
  row_key jsonb not null,
  since timestamptz not null default clock_timestamp(),
  waits text not null check (waits in ('uses', 'old', 'origin')),
  primary key (session_id, source_table, row_key)
);
create index session_use_waiting_entry on public.session_use_waiting(source_table, row_key);

create table public.session_use_propagation (
  source_table text not null,
  row_key jsonb not null,
  child_table text,
  after_key jsonb,
  queued_at timestamptz not null default clock_timestamp(),
  primary key (source_table, row_key)
);

alter table public.session_use_state enable row level security;
alter table public.session_use_broker_records enable row level security;
alter table public.session_use_own_records enable row level security;
alter table public.session_use_floor_losses enable row level security;
alter table public.session_use_closures enable row level security;
alter table public.session_use_sessions enable row level security;
alter table public.session_use_census enable row level security;
alter table public.session_use_restore_jobs enable row level security;
alter table public.session_use_historical_accounts enable row level security;
alter table public.session_use_work enable row level security;
alter table public.session_use_waiting enable row level security;
alter table public.session_use_propagation enable row level security;

revoke all on public.session_use_state, public.session_use_broker_records,
  public.session_use_own_records,
  public.session_use_floor_losses, public.session_use_closures,
  public.session_use_sessions, public.session_use_census,
  public.session_use_restore_jobs, public.session_use_historical_accounts, public.session_use_work,
  public.session_use_waiting, public.session_use_propagation from public, dispatch_app;

create policy dispatch_row_security on public.session_use_state to dispatch_app using(false) with check(false);
create policy dispatch_row_security on public.session_use_broker_records to dispatch_app using(false) with check(false);
create policy dispatch_row_security on public.session_use_own_records to dispatch_app using(false) with check(false);
create policy dispatch_row_security on public.session_use_floor_losses to dispatch_app using(false) with check(false);
create policy dispatch_row_security on public.session_use_closures to dispatch_app using(false) with check(false);
create policy dispatch_row_security on public.session_use_sessions to dispatch_app using(false) with check(false);
create policy dispatch_row_security on public.session_use_census to dispatch_app using(false) with check(false);
create policy dispatch_row_security on public.session_use_restore_jobs to dispatch_app using(false) with check(false);
create policy dispatch_row_security on public.session_use_historical_accounts to dispatch_app using(false) with check(false);
create policy dispatch_row_security on public.session_use_work to dispatch_app using(false) with check(false);
create policy dispatch_row_security on public.session_use_waiting to dispatch_app using(false) with check(false);
create policy dispatch_row_security on public.session_use_propagation to dispatch_app using(false) with check(false);

create policy dispatch_other_roles on public.session_use_state using(not(select public.dispatch_request_role() or current_user='dispatch_open'));
create policy dispatch_other_roles on public.session_use_broker_records using(not(select public.dispatch_request_role() or current_user='dispatch_open'));
create policy dispatch_other_roles on public.session_use_own_records using(not(select public.dispatch_request_role() or current_user='dispatch_open'));
create policy dispatch_other_roles on public.session_use_floor_losses using(not(select public.dispatch_request_role() or current_user='dispatch_open'));
create policy dispatch_other_roles on public.session_use_closures using(not(select public.dispatch_request_role() or current_user='dispatch_open'));
create policy dispatch_other_roles on public.session_use_sessions using(not(select public.dispatch_request_role() or current_user='dispatch_open'));
create policy dispatch_other_roles on public.session_use_census using(not(select public.dispatch_request_role() or current_user='dispatch_open'));
create policy dispatch_other_roles on public.session_use_restore_jobs using(not(select public.dispatch_request_role() or current_user='dispatch_open'));
create policy dispatch_other_roles on public.session_use_historical_accounts using(not(select public.dispatch_request_role() or current_user='dispatch_open'));
create policy dispatch_other_roles on public.session_use_work using(not(select public.dispatch_request_role() or current_user='dispatch_open'));
create policy dispatch_other_roles on public.session_use_waiting using(not(select public.dispatch_request_role() or current_user='dispatch_open'));
create policy dispatch_other_roles on public.session_use_propagation using(not(select public.dispatch_request_role() or current_user='dispatch_open'));
