-- replaces: 20261101144901_handoffs.up.sql sha256:0d4f79c1ca7a11c2597c6498fa3f4d982f23cdeea05e1e006028da50c2b7a82b
-- replaces: 20261101144901_handoffs.up.sql sha256:2b94ca17a122d86bf15106dd3bd12b5915d17ed1f4b4366077a940c922fbe6f5
-- replaces: 20261101144901_handoffs.up.sql sha256:04d2fc82a8ed3c75c5f40c55b01b946c7e95276f1e33f4f0728fb96dddfa9b00
create table handoffs (
  id uuid primary key default gen_random_uuid(),
  issue_key text not null references issues(key) on delete cascade,
  phase text not null check (phase ~ '^[a-z][a-z0-9-]{0,31}$'),
  version integer not null check (version > 0),
  body text not null,
  author jsonb not null,
  created_at timestamptz not null default now(),
  unique (issue_key, phase, version)
);
