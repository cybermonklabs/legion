create table github_app_coverage (
  app_client_id text primary key,
  checked_at timestamptz,
  reserved_until timestamptz
);
