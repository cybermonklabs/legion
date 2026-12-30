-- replaces: 0137_request_keys.up.sql sha256:a50e844ef0ba7898d1f2e29d356deaac4b83deccba07c64eda51404e0afba12f
-- replaces: 0137_request_keys.up.sql sha256:f045836a12bbdefb4188ea2e2ade0d173fda60e4f0445a893bbc19ed4d055ad0
-- replaces: 0137_request_keys.up.sql sha256:5195c7defd6a5a8fc5bbf293699381038bdecead9ecc2c5dcbe4d00d8c9d3319
-- replaces: 0137_request_keys.up.sql sha256:3b22f31fd08eebcacb9cfac56bac2f6c39658e6d248f7afbb4d6668822abb1bf
-- replaces: 0137_request_keys.up.sql sha256:e3f2de4fd26bc475abf418e40371508b926247c934c179f0218f2b30ba4ab998
-- replaces: 0137_request_keys.up.sql sha256:98a0c7f66d3c426d0ebb04a37e53c1b7137ac59bf0d8a5ad03fc5e325bc784b0
-- replaces: 0137_request_keys.up.sql sha256:6a155acb5c73600b881d9d01e0150399390717338183afbc52f9a39bf2e806cc
create table request_keys (
  login text not null,
  idempotency_key text not null,
  request_digest text not null,
  method text not null,
  path text not null,
  attempt integer not null default 1,
  leased_at timestamptz default now(),
  status integer,
  headers jsonb,
  response bytea,
  recovery jsonb,
  committed_at timestamptz,
  created_at timestamptz not null default now(),
  primary key (login, idempotency_key),
  check (attempt >= 1),
  check (status is null or leased_at is null),
  check (status is not null or (headers is null and response is null))
);

create index request_keys_created_at on request_keys (created_at);
create index request_keys_owed_sends on request_keys (created_at)
  where status is null and recovery ? 'message_id';
