alter table artifact_reviews add column query_revision bigint;

create table spec_query_heads (
  issue_key text primary key,
  revision bigint not null check (revision >= 0),
  digest text not null,
  definition text not null
);

create table spec_query_snapshots (
  issue_key text not null,
  revision bigint not null,
  digest text not null,
  definition text not null,
  record bytea not null,
  payload jsonb not null,
  payload_version text not null,
  taken_at timestamptz not null default clock_timestamp(),
  primary key (issue_key, revision)
);
